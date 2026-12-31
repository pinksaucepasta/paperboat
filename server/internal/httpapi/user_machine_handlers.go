package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/access"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

func userMachinePairings(service *usermachines.Service) http.HandlerFunc {
	type request struct {
		Verifier                string          `json:"verifier"`
		EnrollmentToken         string          `json:"enrollment_token"`
		Alias                   string          `json:"alias"`
		Platform                string          `json:"platform"`
		DeviceType              string          `json:"device_type,omitempty"`
		Architecture            string          `json:"architecture"`
		WorkspaceRoot           string          `json:"workspace_root"`
		RuntimeVersions         json.RawMessage `json:"runtime_versions"`
		PublicIdentityKey       string          `json:"public_identity_key"`
		AcceptBetaPlatform      bool            `json:"accept_beta_platform,omitempty"`
		SSHUser                 string          `json:"ssh_user,omitempty"`
		SSHPort                 uint16          `json:"ssh_port,omitempty"`
		CanReuseRuntimeIdentity bool            `json:"can_reuse_runtime_identity,omitempty"`
		KeepAwake               bool            `json:"keep_awake,omitempty"`
		AliasExplicit           bool            `json:"alias_explicit,omitempty"`
		ReplacesMachineID       string          `json:"replaces_machine_id,omitempty"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		var body request
		if !decodeClientJSON(w, r, &body) {
			return
		}
		pairing, err := service.CreatePairing(r.Context(), usermachines.PairingInput{Verifier: body.Verifier, EnrollmentToken: body.EnrollmentToken, Alias: body.Alias, Platform: body.Platform, DeviceType: body.DeviceType, Architecture: body.Architecture, WorkspaceRoot: body.WorkspaceRoot, RuntimeVersions: body.RuntimeVersions, PublicIdentityKey: body.PublicIdentityKey, AcceptBetaPlatform: body.AcceptBetaPlatform, SSHUser: body.SSHUser, SSHPort: body.SSHPort, CanReuseRuntimeIdentity: body.CanReuseRuntimeIdentity, KeepAwake: body.KeepAwake, AliasExplicit: body.AliasExplicit, ReplacesMachineID: body.ReplacesMachineID})
		if err != nil {
			if writePairingRejection(w, r, err) {
				return
			}
			switch {
			case writeConfirmEmailFirst(w, r, err):
			case writePlanLimitReached(w, r, err):
			case errors.Is(err, usermachines.ErrBandwidthDenied):
				writeError(w, r, http.StatusForbidden, "machine_plan_inactive", "The machine plan is inactive or its billing period has ended. Update billing and create a new install command.")
			case errors.Is(err, usermachines.ErrSeatUnavailable):
				writeError(w, r, http.StatusConflict, "machine_seat_unavailable", "No machine seat is available. Free a seat or update the plan, then create a new install command.")
			case errors.Is(err, teams.ErrSSORequired):
				writeWorkspaceError(w, r, workspace.ErrSSORequired)
			case writeTeamMachineRefusal(w, r, err):
			case errors.Is(err, usermachines.ErrMachineIdentityConflict):
				writeError(w, r, http.StatusConflict, "machine_identity_conflict", "This machine identity belongs to another account.")
			case writeMachineNameTaken(w, r, err):
			case errors.Is(err, usermachines.ErrProvisioningUnavailable):
				writeError(w, r, http.StatusServiceUnavailable, "machine_provisioning_unavailable", "Machine setup is temporarily unavailable. Create a new install command after service recovers.", err)
			case errors.Is(err, usermachines.ErrInvalidPairing), errors.Is(err, usermachines.ErrInvalidMachineName), errors.Is(err, usermachines.ErrEnrollmentState):
				writeError(w, r, http.StatusBadRequest, "invalid_user_machine_pairing", "Pairing details are invalid or unsupported.")
			default:
				writeError(w, r, http.StatusInternalServerError, "user_machine_pairing_failed", "Unable to register this machine. Create a new install command and retry.", err)
			}
			return
		}
		answer := struct {
			usermachines.Pairing
			// Installation is what POST /v1/machines/pairings/installation answers for this verifier and key.
			Installation json.RawMessage `json:"installation,omitempty"`
		}{Pairing: pairing}
		if strings.TrimSpace(body.EnrollmentToken) != "" {
			// The token approved this pairing: its material goes with the answer. If it cannot be read now, or this
			// answer is lost, the machine asks for it with its verifier.
			if material, err := service.ConsumeInstallationForIdentityState(r.Context(), body.Verifier, body.PublicIdentityKey, false); err == nil {
				answer.Installation = material
			}
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: answer})
	}
}

func machineSetup(service *usermachines.Service) http.HandlerFunc {
	type request struct {
		Alias              string          `json:"alias"`
		Platform           string          `json:"platform"`
		DeviceType         string          `json:"device_type,omitempty"`
		Architecture       string          `json:"architecture"`
		WorkspaceRoot      string          `json:"workspace_root"`
		PublicIdentityKey  string          `json:"public_identity_key"`
		RuntimeVersions    json.RawMessage `json:"runtime_versions"`
		AcceptBetaPlatform bool            `json:"accept_beta_platform,omitempty"`
		KeepAwake          bool            `json:"keep_awake,omitempty"`
		AliasExplicit      bool            `json:"alias_explicit,omitempty"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body request
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		machine, err := service.Setup(r.Context(), principal.User.ID, usermachines.SetupInput{
			Alias: body.Alias, Platform: body.Platform, DeviceType: body.DeviceType, Architecture: body.Architecture,
			WorkspaceRoot: body.WorkspaceRoot, PublicIdentityKey: body.PublicIdentityKey,
			RuntimeVersions: body.RuntimeVersions, AcceptBetaPlatform: body.AcceptBetaPlatform,
			KeepAwake: body.KeepAwake, AliasExplicit: body.AliasExplicit, CLIClientSessionID: principal.Client.SessionID,
		})
		var full *usermachines.RecipeFullError
		switch {
		case writeConfirmEmailFirst(w, r, err):
		case writePlanLimitReached(w, r, err):
		case errors.As(err, &full):
			writeErrorDetails(w, r, http.StatusConflict, "recipe_full", "Recipe "+full.Name+" has reached its max_machines. A machine leaves the recipe when it is removed; to allow more, raise max_machines and run pb recipe update.", map[string]any{"recipe": full.Name, "max_machines": full.Max})
		case errors.Is(err, usermachines.ErrRecipeSessionUsed):
			writeError(w, r, http.StatusConflict, "recipe_session_used", "This recipe session already set up another machine; run the recipe install again to start a new one.")
		case errors.Is(err, usermachines.ErrRecipeMachineExists):
			writeError(w, r, http.StatusConflict, "recipe_machine_exists", "This machine is already registered in Paperboat; a recipe install only adds new machines. Run `pb uninstall`, then the recipe install again.")
		case errors.Is(err, usermachines.ErrRecipeUnavailable):
			writeError(w, r, http.StatusUnauthorized, "recipe_invalid", "This recipe token is not valid: the recipe was revoked or the token was mistyped.")
		case errors.Is(err, usermachines.ErrInvalidSetup):
			writeError(w, r, http.StatusBadRequest, "invalid_machine_setup", "Machine setup details are invalid or unsupported.")
		case errors.Is(err, teams.ErrSSORequired):
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
		case writeTeamMachineRefusal(w, r, err):
		case errors.Is(err, usermachines.ErrMachineIdentityConflict):
			writeError(w, r, http.StatusConflict, "machine_identity_conflict", "This machine identity is already registered to another account.")
		case writeMachineNameTaken(w, r, err):
		case err != nil:
			writeError(w, r, http.StatusInternalServerError, "machine_setup_failed", "Unable to set up this machine.", err)
		default:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: machine})
		}
	}
}

func authenticatedMachineInstallation(service *usermachines.Service) http.HandlerFunc {
	type request struct {
		Verifier                string `json:"verifier"`
		PublicIdentityKey       string `json:"public_identity_key"`
		InstallationGeneration  int64  `json:"installation_generation"`
		SSHUser                 string `json:"ssh_user,omitempty"`
		SSHPort                 uint16 `json:"ssh_port,omitempty"`
		CanReuseRuntimeIdentity bool   `json:"can_reuse_runtime_identity,omitempty"`
		KeepAwake               bool   `json:"keep_awake,omitempty"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := principalFromContext(r.Context())
		if !ok || principal.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body request
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		result, err := service.PrepareAuthenticatedMachineInstallation(r.Context(), principal.User.ID, principal.Client.SessionID, r.PathValue("machine_id"), usermachines.AuthenticatedMachineInstallationInput{
			OperationID: r.Header.Get("Idempotency-Key"), Verifier: body.Verifier,
			PublicIdentityKey: body.PublicIdentityKey, InstallationGeneration: body.InstallationGeneration,
			SSHUser: body.SSHUser, SSHPort: body.SSHPort,
			CanReuseRuntimeIdentity: body.CanReuseRuntimeIdentity,
			KeepAwake:               body.KeepAwake,
		})
		switch {
		case errors.Is(err, usermachines.ErrInvalidMachineInstallation):
			writeError(w, r, http.StatusConflict, "machine_installation_invalid", "Machine installation changed before installation material could be issued. Retry setup.")
		case errors.Is(err, usermachines.ErrMachineInstallationOperationConflict):
			writeError(w, r, http.StatusConflict, "idempotency_key_conflict", "Idempotency-Key conflicts with an existing Machine installation request.")
		case errors.Is(err, usermachines.ErrProvisioningUnavailable):
			writeError(w, r, http.StatusServiceUnavailable, "machine_installation_unavailable", "Machine installation provisioning is temporarily unavailable.", err)
		case err != nil:
			writeError(w, r, http.StatusInternalServerError, "machine_installation_failed", "Unable to prepare machine installation material.", err)
		default:
			noStore(w)
			writeJSON(w, http.StatusCreated, SuccessResponse{Data: result})
		}
	}
}

func userMachineEnrollmentStart(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body struct {
			Workspace string `json:"workspace"`
		}
		if r.Body != nil {
			decoder := json.NewDecoder(io.LimitReader(r.Body, 1025))
			if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeError(w, r, http.StatusBadRequest, "validation_failed", "Request body accepts only the destination workspace.")
				return
			}
		}
		if pin, pinned := workspace.Pinned(r.Context()); pinned {
			if body.Workspace != "" && body.Workspace != pin.ID {
				writeOtherWorkspace(w, r, pin)
				return
			}
			body.Workspace = pin.ID
		}
		team := body.Workspace
		if team == "personal" {
			team = ""
		}
		result, err := service.StartEnrollmentWithOptions(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), usermachines.EnrollmentOptions{Origin: p.origin(), WorkspaceTeamID: team})
		if err != nil {
			if writeConfirmEmailFirst(w, r, err) || writePlanLimitReached(w, r, err) {
				return
			}
			if writeTeamMachineRefusal(w, r, err) {
				return
			}
			if errors.Is(err, usermachines.ErrWorkspaceForbidden) {
				writeEnrollmentForbidden(w, r)
				return
			}
			if errors.Is(err, usermachines.ErrIdempotencyKeyRequired) {
				writeError(w, r, http.StatusBadRequest, "idempotency_key_required", "A valid Idempotency-Key header is required.")
				return
			}
			if errors.Is(err, usermachines.ErrIdempotencyKeyConflict) {
				writeError(w, r, http.StatusConflict, "idempotency_key_conflict", "This Idempotency-Key was already used for an install command of another sign-in. Use a new key.")
				return
			}
			writeError(w, r, http.StatusInternalServerError, "user_machine_enrollment_start_failed", "Unable to start machine enrollment.", err)
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: result})
	}
}

func userMachineEnrollmentStatus(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		result, err := service.Enrollment(r.Context(), p.User.ID, r.PathValue("enrollment_id"))
		if errors.Is(err, usermachines.ErrWorkspaceForbidden) {
			writeEnrollmentForbidden(w, r)
			return
		}
		if errors.Is(err, usermachines.ErrEnrollmentNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_enrollment_not_found", "User-machine enrollment was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "temporarily_unavailable", "User-machine enrollment status is temporarily unavailable. Retry after service recovers.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result})
	}
}

func userMachineEnrollmentCancel(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if err := service.CancelEnrollment(r.Context(), p.User.ID, r.PathValue("enrollment_id")); errors.Is(err, usermachines.ErrEnrollmentState) {
			writeError(w, r, http.StatusConflict, "user_machine_enrollment_not_cancellable", "User-machine enrollment cannot be cancelled in its current state.")
			return
		} else if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "temporarily_unavailable", "User-machine enrollment could not be cancelled. Retry after service recovers.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]bool{"cancelled": true}})
	}
}

func userMachineEnrollmentRetry(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		result, err := service.RetryEnrollment(r.Context(), p.origin(), p.User.ID, r.PathValue("enrollment_id"))
		if writePlanLimitReached(w, r, err) || writeTeamMachineRefusal(w, r, err) {
			return
		}
		if errors.Is(err, usermachines.ErrWorkspaceForbidden) {
			writeEnrollmentForbidden(w, r)
			return
		}
		if errors.Is(err, usermachines.ErrEnrollmentState) {
			writeError(w, r, http.StatusConflict, "user_machine_enrollment_not_retryable", "User-machine enrollment cannot be retried in its current state.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "temporarily_unavailable", "User-machine enrollment could not be retried. Retry after service recovers.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result})
	}
}

type userMachineInstallationConsumer interface {
	ConsumeInstallationForIdentityState(context.Context, string, string, bool) (json.RawMessage, error)
}

func userMachineInstallationConsume(service userMachineInstallationConsumer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Verifier          string `json:"verifier"`
			PublicIdentityKey string `json:"public_identity_key"`
			RuntimeEnrolled   bool   `json:"runtime_enrolled"`
		}
		if !decodeClientJSON(w, r, &body) {
			return
		}
		material, err := service.ConsumeInstallationForIdentityState(r.Context(), body.Verifier, body.PublicIdentityKey, body.RuntimeEnrolled)
		if err != nil {
			switch {
			case errors.Is(err, usermachines.ErrInstallationPending):
				writeError(w, r, http.StatusConflict, "user_machine_approval_pending", "Waiting for approval in the browser.")
			case errors.Is(err, usermachines.ErrInstallationDenied):
				writeError(w, r, http.StatusForbidden, "user_machine_pairing_denied", "This machine wasn’t approved. Start pairing again.")
			case errors.Is(err, usermachines.ErrInstallationExpired):
				writeError(w, r, http.StatusGone, "user_machine_pairing_expired", "This pairing request expired. Start pairing again.")
			case errors.Is(err, usermachines.ErrInstallationUnavailable):
				writeError(w, r, http.StatusGone, "user_machine_installation_unavailable", "Installation material is unavailable or has already been used.")
			default:
				writeError(w, r, http.StatusServiceUnavailable, "temporarily_unavailable", "Machine installation authority is temporarily unavailable. Retry after service recovers.", err)
			}
			return
		}
		var data any
		if err := json.Unmarshal(material, &data); err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: data})
	}
}

// machineListWait bounds one machine list request below the server's 15 s request timeout.
const machineListWait = 10 * time.Second

func machinesList(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		opts, ok := readMachineListQuery(w, r, p.User.ID)
		if !ok {
			return
		}
		// The wait stays below the server's request timeout, so a slow list answers a clear, retryable 503 instead
		// of the generic timeout.
		listCtx, cancel := context.WithTimeout(personalWorkspaceContext(r.Context()), machineListWait)
		defer cancel()
		items, total, more, err := service.ListInventory(listCtx, p.User.ID, opts)
		if expectedHTTPErrorOnly(err, context.Canceled) {
			return // the caller gave up (daemons wait 2 s); nobody reads a reply and it is not a server fault
		}
		if expectedHTTPErrorOnly(err, context.DeadlineExceeded) && r.Context().Err() == nil {
			w.Header().Set("Retry-After", "5")
			writeError(w, r, http.StatusServiceUnavailable, "machine_list_busy", "The machine list is busy. Retry in a few seconds.")
			return
		}
		if err != nil {
			writeError(w, r, 500, "internal_error", "Unable to list machines.", err)
			return
		}
		data := paging.ByOffset(items, opts.Limit, opts.Offset, total)
		if more && len(items) > 0 {
			last := items[len(items)-1].Position()
			data.NextCursor = cursorList(r, "machines", p.User.ID).Cursor(last.Key, last.ID)
		}
		writeJSON(w, 200, SuccessResponse{Data: data})
	}
}

// readMachineListQuery reads GET /v1/machines: the inventory filters, platform (linux, macos, windows, android, app), tag (a
// workspace policy tag, with or without "tag:"), and either offset or cursor (keyset: online machines first, then by alias, then id).
func readMachineListQuery(w http.ResponseWriter, r *http.Request, account string) (usermachines.InventoryOptions, bool) {
	values := r.URL.Query()
	bad := func() (usermachines.InventoryOptions, bool) {
		writeError(w, r, 400, "invalid_inventory_query", "Use one valid limit (1–200), an offset or a cursor, and supported inventory filters.")
		return usermachines.InventoryOptions{}, false
	}
	if len(values["platform"]) > 1 || len(values["tag"]) > 1 || len(values["source"]) > 1 {
		return bad()
	}
	query, after, ok := readKeysetInventoryQuery(w, r, cursorList(r, "machines", account), []string{"online", "offline", "pending"}, "platform", "tag", "source")
	if !ok {
		return usermachines.InventoryOptions{}, false
	}
	opts := usermachines.InventoryOptions{Limit: query.Limit, Offset: query.Offset, Q: query.Q, State: query.State, Owner: query.Owner}
	if after != nil {
		opts.After = &usermachines.InventoryPosition{Key: after[0], ID: after[1]}
	}
	switch platform := values.Get("platform"); platform {
	case "":
	case "linux", "windows", "android", "app":
		opts.Platform = platform
	case "macos":
		opts.Platform = "darwin"
	default:
		return bad()
	}
	switch source := values.Get("source"); source {
	case "", "recipe", "direct":
		opts.Source = source
	default:
		return bad()
	}
	tag := strings.TrimPrefix(values.Get("tag"), "tag:")
	if values.Has("tag") && !policy.ValidName(tag) {
		return bad()
	}
	opts.Tag = tag
	return opts, true
}

// A machine list cursor is the last row's sort key and id; every row it selects is still authorized by the query.
// machinesSummary counts the selected workspace's machines (GET /v1/machines/summary): the dashboard's totals,
// authorized exactly as GET /v1/machines.
func machinesSummary(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		for key := range r.URL.Query() {
			if key != "workspace" {
				writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "The machine summary takes only workspace.")
				return
			}
		}
		summary, err := service.Summary(personalWorkspaceContext(r.Context()), p.User.ID)
		if expectedHTTPErrorOnly(err, context.Canceled) {
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Unable to count machines.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: summary})
	}
}

func userMachineOverview(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePersonalWorkspaceTarget(w, r) {
			return
		}
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		overview, err := service.Overview(r.Context(), p.User.ID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Unable to load machine usage.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: overview})
	}
}

func transferDestinationDefault(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		switch r.Method {
		case http.MethodGet:
			machine, err := service.TransferDestinationDefault(r.Context(), p.User.ID)
			if errors.Is(err, usermachines.ErrNotFound) {
				writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": false, "machine": nil}})
				return
			}
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_default_failed", "Unable to load the default transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": true, "machine": machine}})
		case http.MethodPut:
			var body struct {
				MachineID string `json:"machine_id"`
			}
			decoder := json.NewDecoder(r.Body)
			if err := decoder.Decode(&body); err != nil || strings.TrimSpace(body.MachineID) == "" {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "A valid machine_id is required.")
				return
			}
			machine, err := service.SetTransferDestinationDefault(r.Context(), p.User.ID, body.MachineID)
			if errors.Is(err, usermachines.ErrTransferDestinationInvalid) {
				writeError(w, r, http.StatusConflict, "transfer_destination_unavailable", "The selected transfer destination is unavailable.")
				return
			}
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_default_failed", "Unable to set the default transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": true, "machine": machine}})
		case http.MethodDelete:
			if err := service.ClearTransferDestinationDefault(r.Context(), p.User.ID); err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_default_failed", "Unable to clear the default transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": false, "machine": nil}})
		}
	}
}

func terminalSessionTransferDestination(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		sessionID := r.PathValue("session_id")
		switch r.Method {
		case http.MethodGet:
			machine, err := service.TerminalSessionTransferDestination(r.Context(), p.User.ID, sessionID)
			if errors.Is(err, usermachines.ErrNotFound) {
				writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": false, "machine": nil}})
				return
			}
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_session_failed", "Unable to load the session transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": true, "machine": machine}})
		case http.MethodPut:
			var body struct {
				MachineID string `json:"machine_id"`
			}
			decoder := json.NewDecoder(r.Body)
			if err := decoder.Decode(&body); err != nil || strings.TrimSpace(body.MachineID) == "" {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "A valid machine_id is required.")
				return
			}
			machine, err := service.SetTerminalSessionTransferDestination(r.Context(), p.User.ID, sessionID, body.MachineID)
			if errors.Is(err, usermachines.ErrTransferDestinationInvalid) {
				writeError(w, r, http.StatusConflict, "transfer_destination_unavailable", "The session or selected transfer destination is unavailable.")
				return
			}
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_session_failed", "Unable to set the session transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": true, "machine": machine}})
		case http.MethodDelete:
			if err := service.ClearTerminalSessionTransferDestination(r.Context(), p.User.ID, sessionID); errors.Is(err, usermachines.ErrNotFound) {
				writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
				return
			} else if err != nil {
				writeError(w, r, http.StatusInternalServerError, "transfer_destination_session_failed", "Unable to clear the session transfer destination.", err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"configured": false, "machine": nil}})
		}
	}
}

func userMachineGet(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		machine, err := service.Get(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, usermachines.ErrNotFound) {
			// "Not found" also covers a live machine this caller cannot see, so only an explicit removal of the
			// caller's own enrollment says "removed"; clients wipe local setup on that answer alone.
			removed, removedErr := service.RemovedBy(r.Context(), p.User.ID, r.PathValue("machine_id"))
			if removedErr != nil {
				writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", removedErr)
				return
			}
			if removed {
				writeError(w, r, http.StatusGone, "user_machine_removed", "This machine was removed from the account.")
				return
			}
			if phone, err := service.Phone(r.Context(), p.User.ID, r.PathValue("machine_id")); err == nil {
				writeJSON(w, http.StatusOK, SuccessResponse{Data: phone})
				return
			}
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: machine})
	}
}

func userMachineRename(service *usermachines.Service, devices *auth.DeviceService) http.HandlerFunc {
	// Both fields are optional, at least one is required, and an explicit null is refused. device_type "" returns
	// the machine to Automatic. Raw values tell an absent field from a null.
	type request struct {
		Alias      json.RawMessage `json:"alias"`
		DeviceType json.RawMessage `json:"device_type"`
	}
	optional := func(raw json.RawMessage) (value *string, ok bool) {
		if len(raw) == 0 {
			return nil, true
		}
		var text string
		if json.Unmarshal(raw, &text) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, false
		}
		return &text, true
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		alias, aliasOK := optional(body.Alias)
		deviceType, typeOK := optional(body.DeviceType)
		if !aliasOK || !typeOK || alias == nil && deviceType == nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Send an alias and/or a device_type, each a string.")
			return
		}
		if deviceType != nil && *deviceType != "" && !devicetype.Valid(*deviceType) {
			writeError(w, r, http.StatusBadRequest, "invalid_device_type", "Use one of the listed machine types, or an empty string for Automatic.")
			return
		}
		id := r.PathValue("machine_id")
		// A phone first: its name is not a hostname, so the rules for a computer's would refuse it.
		_, err := service.PhoneName(r.Context(), p.User.ID, id)
		var machine usermachines.UserMachine
		switch {
		case err == nil:
			machine, err = service.UpdatePhone(r.Context(), p.User.ID, id, alias, deviceType, devices.MaxClientLabelLength())
		case errors.Is(err, usermachines.ErrNotFound):
			machine, err = service.Update(r.Context(), p.User.ID, id, alias, deviceType)
		}
		switch {
		case errors.Is(err, usermachines.ErrInvalidPhoneName):
			writeError(w, r, http.StatusBadRequest, "invalid_machine_name", "Use a short name without line breaks.")
		case errors.Is(err, usermachines.ErrInvalidMachineName):
			writeError(w, r, http.StatusBadRequest, "invalid_machine_name", "Use a valid lowercase machine alias of 1–63 characters.")
		case errors.Is(err, usermachines.ErrInvalidDeviceType):
			writeError(w, r, http.StatusBadRequest, "invalid_device_type", "Use one of the listed machine types, or an empty string for Automatic.")
		case writeMachineNameTaken(w, r, err):
		case errors.Is(err, usermachines.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
		case err != nil && alias == nil:
			writeError(w, r, http.StatusInternalServerError, "machine_device_type_failed", "Unable to set this machine's type.", err)
		case err != nil:
			writeError(w, r, http.StatusInternalServerError, "machine_rename_failed", "Unable to rename this machine.", err)
		default:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: machine})
		}
	}
}

func userMachineConnectionDescriptor(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body struct {
			TerminalSessionID string `json:"terminal_session_id"`
			SourceMachineID   string `json:"source_machine_id"`
			CreateSession     *struct {
				Name           string `json:"name"`
				IdempotencyKey string `json:"idempotency_key"`
				// ClientStarts: the client starts the shell itself, in a folder of its own choice.
				ClientStarts bool `json:"client_starts"`
			} `json:"create_session"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		terminalSessionID := body.TerminalSessionID
		var created *usermachines.TerminalSession
		if body.CreateSession != nil {
			// create-and-connect collapses session creation and descriptor
			// issuance into one round trip. The idempotency key makes retried
			// requests resolve the same durable session.
			if terminalSessionID != "" || strings.TrimSpace(body.CreateSession.IdempotencyKey) == "" {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must not mix terminal_session_id with create_session.")
				return
			}
			item, err := service.CreateConnectedTerminalSession(r.Context(), p.User.ID, body.SourceMachineID, p.Client.SessionID, r.PathValue("machine_id"), body.CreateSession.Name, body.CreateSession.IdempotencyKey, body.CreateSession.ClientStarts)
			if userMachineTerminalSessionError(w, r, err) {
				return
			}
			terminalSessionID = item.ID
			created = &item
		}
		response, err := service.ConnectTerminalSession(r.Context(), p.User.ID, body.SourceMachineID, r.PathValue("machine_id"), p.Client.SessionID, terminalSessionID)
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "connector_unavailable", "Machine credentials are unavailable.", err)
			return
		}
		if created != nil {
			writeJSON(w, http.StatusCreated, SuccessResponse{Data: map[string]any{"descriptor": response, "terminal_session": created}})
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
	}
}

func sharedTerminalConnectionDescriptor(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body struct {
			SourceMachineID string `json:"source_machine_id"`
		}
		if !decodeClientJSON(w, r, &body) {
			return
		}
		response, err := service.ConnectSharedTerminalSession(r.Context(), p.User.ID, body.SourceMachineID, p.Client.SessionID, r.PathValue("session_id"))
		if errors.Is(err, usermachines.ErrAmbiguousTeamAccess) {
			writeError(w, r, http.StatusConflict, "ambiguous_team_access", "More than one team gives you access to this item. Ask an admin to keep access in one team for now.")
			return
		}
		switch {
		case errors.Is(err, teams.ErrSSORequired):
			writeWorkspaceError(w, r, workspace.ErrSSORequired)
		case errors.Is(err, usermachines.ErrTerminalSessionNotFound), errors.Is(err, usermachines.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
		case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable):
			writeError(w, r, http.StatusConflict, "terminal_host_unavailable", "The terminal host is unavailable.")
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "connector_unavailable", "Terminal credentials are unavailable.", err)
		default:
			slog.InfoContext(r.Context(), "shared terminal descriptor issued", "component", "paperboat-server", "operation", "http_machines", "stage", "shared_descriptor", "machine_generation", response.MachineGeneration, "connectable", response.Connectable, "capabilities", len(response.Capabilities))
			writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
		}
	}
}

func userMachineExecDescriptor(service *usermachines.Service) http.HandlerFunc {
	return userMachineOperationDescriptor(service.ExecDescriptor)
}

// userMachineSSHDescriptor issues a managed SSH operation credential (usermachines.Service.SSHDescriptor).
func userMachineSSHDescriptor(service *usermachines.Service) http.HandlerFunc {
	return userMachineOperationDescriptor(service.SSHDescriptor)
}

func userMachineOperationDescriptor(issue func(context.Context, string, string, string, string, string) (usermachines.ExecDescriptor, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body struct {
			SourceMachineID string `json:"source_machine_id"`
			OperationID     string `json:"operation_id"`
		}
		decoder := json.NewDecoder(r.Body)
		if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must contain a valid source machine and operation ID.")
			return
		}
		response, err := issue(r.Context(), p.User.ID, body.SourceMachineID, r.PathValue("machine_id"), p.Client.SessionID, body.OperationID)
		if writeSDKLimitError(w, r, err) {
			return
		}

		if errors.Is(err, auth.ErrOutsideTokenScope) {
			writeError(w, r, http.StatusForbidden, "outside_token_scope", "The API token does not allow this session, workspace or machine action.")
			return
		}
		if errors.Is(err, auth.ErrOutsideReach) {
			writeError(w, r, http.StatusForbidden, "outside_recipe_reach", "This machine’s recipe doesn’t allow that action on that machine. Add it to `reach` in the recipe file and run `pb recipe update -f <file>`.")
			return
		}

		if errors.Is(err, usermachines.ErrAmbiguousTeamAccess) {
			writeError(w, r, http.StatusConflict, "ambiguous_team_access", "More than one team gives you access to this item. Ask an admin to keep access in one team for now.")
			return
		}
		if errors.Is(err, usermachines.ErrExecOperationInvalid) {
			writeError(w, r, http.StatusBadRequest, "invalid_operation_id", "Operation ID is invalid.")
			return
		}
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) {
			writeError(w, r, http.StatusConflict, "machine_not_ready", "Machine is not ready for execution.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "credential_unavailable", "Execution credentials are unavailable.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
	}
}

func userMachineFileTransferDescriptor(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.Client == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "CLI authentication is required.")
			return
		}
		var body struct {
			SourceMachineID   string `json:"source_machine_id"`
			SessionID         string `json:"session_id"`
			RequestID         string `json:"request_id"`
			ManifestDigest    string `json:"manifest_digest"`
			TransferMode      string `json:"transfer_mode"`
			TransferDirection string `json:"transfer_direction"`
			DeclaredBytes     int64  `json:"declared_bytes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		response, err := service.FileTransferDescriptorForRequest(r.Context(), p.User.ID, body.SourceMachineID, r.PathValue("machine_id"), p.Client.SessionID, body.SessionID, body.RequestID, body.ManifestDigest, usermachines.TransferIntent{Direction: body.TransferDirection, Mode: body.TransferMode, DeclaredBytes: body.DeclaredBytes})
		if writeSDKLimitError(w, r, err) {
			return
		}

		if errors.Is(err, auth.ErrOutsideTokenScope) {
			writeError(w, r, http.StatusForbidden, "outside_token_scope", "The API token does not allow this session, workspace or file transfer.")
			return
		}
		if errors.Is(err, auth.ErrOutsideReach) {
			writeError(w, r, http.StatusForbidden, "outside_recipe_reach", "This machine’s recipe doesn’t allow file transfer to that machine. Add it to `reach` in the recipe file and run `pb recipe update -f <file>`.")
			return
		}

		var tooLarge *usermachines.TransferTooLargeError
		if errors.As(err, &tooLarge) {
			writeErrorDetails(w, r, http.StatusConflict, "transfer_too_large", fmt.Sprintf("This transfer is %d bytes. Automatic sends up to %d bytes. Use --unlimited to send directly or through your own relay.", tooLarge.TotalBytes, tooLarge.MaxBytes), map[string]any{"total_bytes": tooLarge.TotalBytes, "max_bytes": tooLarge.MaxBytes})
			return
		}
		if errors.Is(err, usermachines.ErrInvalidTransferIntent) {
			writeError(w, r, http.StatusBadRequest, "invalid_transfer_intent", "transfer_mode must be automatic or unlimited, and declared_bytes must be the prepared batch's total (the accepted inbox request's total for team sends).")
			return
		}
		if errors.Is(err, usermachines.ErrAmbiguousTeamAccess) {
			writeError(w, r, http.StatusConflict, "ambiguous_team_access", "More than one team gives you access to this item. Ask an admin to keep access in one team for now.")
			return
		}
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Source or destination machine was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) {
			writeError(w, r, http.StatusConflict, "machine_capability_unavailable", "Destination machine cannot receive files.")
			return
		}
		if errors.Is(err, usermachines.ErrMachineOffline) {
			writeError(w, r, http.StatusConflict, "machine_offline", "Destination machine is offline.")
			return
		}
		if errors.Is(err, teaminbox.ErrPending) || errors.Is(err, teaminbox.ErrDeclined) || errors.Is(err, teaminbox.ErrExpired) || errors.Is(err, teaminbox.ErrRevoked) || errors.Is(err, teaminbox.ErrConflict) {
			teamInboxError(w, r, err)
			return
		}
		if errors.Is(err, access.ErrTerminalSessionNotFound) {
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if errors.Is(err, access.ErrTunnelUnavailable) || errors.Is(err, access.ErrTerminalRuntimeUnavailable) {
			writeError(w, r, http.StatusConflict, "machine_offline", "Session host is offline.")
			return
		}
		if errors.Is(err, usermachines.ErrProvisioningUnavailable) {
			writeError(w, r, http.StatusConflict, "machine_offline", "Destination machine is offline.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "file_transfer_unavailable", "File transfer credentials are unavailable.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
	}
}

func userMachineConnectionReadiness(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		response, err := service.ConnectionReadinessForTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), r.URL.Query().Get("terminal_session_id"))
		if errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		}
		if errors.Is(err, usermachines.ErrTerminalSessionNotFound) {
			writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
			return
		}
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "connector_unavailable", "Machine status is unavailable.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: response})
	}
}

func userMachineTerminalSessionsList(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		query, valid := readInventoryQuery(w, r, []string{"running", "closed", "unavailable"}, true)
		if !valid {
			return
		}
		items, total, err := service.ListTerminalSessionInventory(personalWorkspaceContext(r.Context()), p.User.ID, r.PathValue("machine_id"), usermachines.InventoryOptions{Limit: query.Limit, Offset: query.Offset, Q: query.Q, State: query.State, Owner: query.Owner, Closed: query.Closed})
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: paging.ByOffset(items, query.Limit, query.Offset, total)})
	}
}

func userMachineTerminalSessionsCreate(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		// The console opens every terminal it creates in the browser, so a create past the
		// open browser terminals limit is refused before a shell starts on the machine.
		if p.Client == nil && p.APIToken == nil && writePlanLimitReached(w, r, service.CheckBrowserTerminalLimit(r.Context(), r.PathValue("machine_id"), "")) {
			return
		}
		item, err := service.CreateConfiguredTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), body.Name, r.Header.Get("Idempotency-Key"))
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: item})
	}
}

// userMachineTerminalSessionsAdopt registers a session the machine started while Paperboat was unreachable.
func userMachineTerminalSessionsAdopt(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		item, err := service.AdoptOfflineTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), r.PathValue("session_id"))
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: item})
	}
}

func userMachineTerminalSessionsRename(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must be valid JSON.")
			return
		}
		item, err := service.RenameTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), r.PathValue("session_id"), body.Name)
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: item})
	}
}

func userMachineTerminalSessionsClose(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		applied, err := service.CloseTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), r.PathValue("session_id"))
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		if !applied {
			writeJSON(w, http.StatusAccepted, SuccessResponse{Data: map[string]string{"operation_state": "pending"}})
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"operation_state": "applied"}})
	}
}

func userMachineTerminalSessionsDelete(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		applied, err := service.DeleteTerminalSession(r.Context(), p.User.ID, r.PathValue("machine_id"), r.PathValue("session_id"))
		if userMachineTerminalSessionError(w, r, err) {
			return
		}
		if !applied {
			writeJSON(w, http.StatusAccepted, SuccessResponse{Data: map[string]string{"purge_state": "pending"}})
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"purge_state": "purged"}})
	}
}

func userMachineTerminalSessionError(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case errors.Is(err, usermachines.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
	case errors.Is(err, usermachines.ErrTerminalSessionNotFound):
		writeError(w, r, http.StatusNotFound, "terminal_session_not_found", "Terminal session was not found.")
	case errors.Is(err, usermachines.ErrTerminalSessionReserved):
		writeError(w, r, http.StatusConflict, "terminal_session_reserved", "The default terminal session cannot be changed this way.")
	case errors.Is(err, usermachines.ErrTerminalSessionNotClosed):
		writeError(w, r, http.StatusConflict, "terminal_session_not_closed", "Close the terminal and wait for the host to confirm it is closed before deleting its history.")
	case errors.Is(err, usermachines.ErrTerminalSessionConflict):
		writeError(w, r, http.StatusConflict, "terminal_session_name_conflict", "A terminal session already uses that name.")
	case errors.Is(err, usermachines.ErrTerminalSessionInvalidName):
		writeError(w, r, http.StatusBadRequest, "invalid_terminal_session_name", "Terminal session name is invalid.")
	case errors.Is(err, usermachines.ErrTerminalSessionIdempotency):
		writeError(w, r, http.StatusBadRequest, "idempotency_key_required", "Idempotency-Key is required.")
	case errors.Is(err, usermachines.ErrMachineCapabilityUnavailable):
		writeError(w, r, http.StatusConflict, "machine_capability_unavailable", "This machine is not configured to host terminals.")
	case errors.Is(err, usermachines.ErrMachineOffline):
		writeError(w, r, http.StatusConflict, "machine_offline", "This terminal host is offline.")
	case expectedHTTPErrorOnly(err, context.Canceled):
		// The caller went away (a CLI exiting after its batch); nobody reads a reply, and it is not a
		// server fault worth an error line.
	default:
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Internal server error.", err)
	}
	return true
}

func userMachineDisconnect(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if err := service.Disconnect(r.Context(), p.User.ID, r.PathValue("machine_id")); errors.Is(err, usermachines.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
			return
		} else if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "temporarily_unavailable", "Machine could not be disconnected. Retry after service recovers.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]bool{"disconnected": true}})
	}
}

// userMachineReplace removes the old record of this computer once its new machine (the path one) works:
// pb pair calls it after the new daemon bound, so a failed reset never strands the old record.
func userMachineReplace(service *usermachines.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var body struct {
			RetiredMachineID string `json:"retired_machine_id"`
		}
		if !decodeClientJSON(w, r, &body) {
			return
		}
		err := service.ReplaceMachine(r.Context(), p.User.ID, body.RetiredMachineID, r.PathValue("machine_id"))
		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]bool{"replaced": true}})
		case errors.Is(err, usermachines.ErrNotFound):
			writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
		case errors.Is(err, usermachines.ErrReplacementTeamMismatch):
			writeError(w, r, http.StatusConflict, "user_machine_replace_team_mismatch", "A machine can only replace another machine in the same workspace. Remove the old machine in the console first.")
		case errors.Is(err, usermachines.ErrAlreadyReplaced):
			writeError(w, r, http.StatusConflict, "user_machine_already_replaced", "The old machine record was already replaced by another machine.")
		default:
			writeError(w, r, http.StatusInternalServerError, "user_machine_replace_failed", "Unable to replace the old machine record.", err)
		}
	}
}

// userMachineDelete removes a machine. Removing a phone signs it out, so a client needs the scope that signs out others.
func userMachineDelete(service *usermachines.Service, devices *auth.DeviceService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		id := r.PathValue("machine_id")
		err := service.Delete(r.Context(), p.User.ID, id)
		if errors.Is(err, usermachines.ErrNotFound) && (p.Client == nil || p.Client.HasScope("clients:revoke")) {
			session, phoneErr := service.PhoneSession(r.Context(), p.User.ID, id)
			if phoneErr == nil {
				err = devices.RevokeClient(r.Context(), p.User.ID, session, "user_revoked")
			}
		}
		if err != nil {
			if errors.Is(err, usermachines.ErrNotFound) {
				writeError(w, r, http.StatusNotFound, "user_machine_not_found", "Machine was not found.")
				return
			}
			writeError(w, r, http.StatusInternalServerError, "user_machine_delete_failed", "Unable to delete this machine.", err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]bool{"deleted": true}})
	}
}

func writePairingRejection(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case expectedHTTPErrorOnly(err, usermachines.ErrEnrollmentTokenExpired):
		writeError(w, r, http.StatusGone, "enrollment_token_expired", "This install command has expired. Create a new install command.")
	case expectedHTTPErrorOnly(err, usermachines.ErrEnrollmentTokenUsed):
		writeError(w, r, http.StatusConflict, "enrollment_token_used", "This install command has already been used. Resume the existing installation on its original machine.")
	case expectedHTTPErrorOnly(err, usermachines.ErrEnrollmentTokenInvalid):
		writeError(w, r, http.StatusBadRequest, "enrollment_token_invalid", "This install command is invalid or revoked. Create a new install command.")
	case expectedHTTPErrorOnly(err, usermachines.ErrPairingPlatformUnsupported):
		writeError(w, r, http.StatusBadRequest, "pairing_platform_unsupported", "This operating system or CPU type isn’t supported. Paperboat supports Linux, macOS, and Windows.")
	default:
		return false
	}
	return true
}

// writeTeamMachineRefusal answers why a team does not get the machine.
func writeTeamMachineRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, teams.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", "Only an owner or admin adds a machine that belongs to the team. Use an API token one of them made, or sign in as yourself with pb login and add this computer to the team.")
	case errors.Is(err, teams.ErrLimit):
		writeTeamLimit(w, r, err)
	case errors.Is(err, teams.ErrSuspended):
		writeError(w, r, http.StatusConflict, "team_suspended", teamSuspendedMessage)
	case errors.Is(err, workspace.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "workspace_unavailable", "This computer is already in Paperboat, outside the team of this API token. Add it to the team first, or use a token of its own workspace.")
	default:
		return false
	}
	return true
}

func writeEnrollmentForbidden(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusForbidden, "workspace_forbidden", "You cannot add machines to that workspace.")
}

// writeConfirmEmailFirst answers an account that a company's sign-in made and its person has not opened themselves yet.
func writeConfirmEmailFirst(w http.ResponseWriter, r *http.Request, err error) bool {
	var confirm *emailpolicy.ConfirmFirstError
	if !errors.As(err, &confirm) {
		return false
	}
	details := map[string]any{"email": confirm.Email}
	if confirm.SignInURL != "" {
		details["console_url"] = confirm.SignInURL
	}
	writeErrorDetails(w, r, http.StatusForbidden, "confirm_email_first", confirm.Error(), details)
	return true
}

// writeMachineNameTaken answers a machine name that another machine, app or device of the workspace has.
func writeMachineNameTaken(w http.ResponseWriter, r *http.Request, err error) bool {
	var taken *machinealias.TakenError
	if !errors.As(err, &taken) {
		return false
	}
	writeError(w, r, http.StatusConflict, "machine_name_conflict", taken.Error())
	return true
}
