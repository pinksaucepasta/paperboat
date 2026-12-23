package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"

	"github.com/getsentry/sentry-go"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/leasedispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

// TunnelLeaseAPI is kept separate from the common operation/event service so
// route wiring can be added without changing the shared router contract.
type TunnelLeaseAPI interface {
	Create(context.Context, tunnelapi.RequestContext, tunnellease.CreateRequest) (tunnellease.CreateResult, error)
	// Temporary reports whether only a lease keeps this tunnel; false for one that does not exist.
	Temporary(ctx context.Context, tunnelID string) (bool, error)
	Get(context.Context, tunnelapi.RequestContext, string) (tunnellease.LeaseResult, error)
	List(context.Context, tunnelapi.RequestContext, string, int) (tunnellease.LeasePage, error)
	CursorAfter(ctx context.Context, request tunnelapi.RequestContext, createdAt time.Time, id string) (string, error)
	Renew(ctx context.Context, request tunnelapi.RequestContext, tunnelID, ownerSessionID string) (tunnellease.LeaseResult, error)
	SetAccess(ctx context.Context, request tunnelapi.RequestContext, tunnelID, accessMode string) (tunnellease.LeaseResult, error)
	Stop(context.Context, tunnelapi.RequestContext, string, tunnellease.MutationRequest) (tunnellease.StopResult, error)
}

// LeaseReadinessAPI is intentionally separate from TunnelLeaseAPI so the
// readiness mutation cannot accidentally be exposed through browser-auth
// handlers. Only a bearer-authenticated owner machine may complete a create.
type LeaseReadinessAPI interface {
	ObserveMachineReadiness(context.Context, tunnelapi.RequestContext, string, string, string, string, string, int64, string, string, string) (tunnellease.LeaseResult, error)
}

func tunnelLeaseCreate(service TunnelLeaseAPI, machineIdentities ...machineRequestVerifier) http.HandlerFunc {
	type request struct {
		tunnelCreateDocument
		Domains []string `json:"domains,omitempty"`
		Lease   struct {
			OwnerMachineID   string `json:"owner_machine_id"`
			OwnerSessionID   string `json:"owner_session_id"`
			OwnerSessionKind string `json:"owner_session_kind"`
		} `json:"lease"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		raw, hash, err := readTunnelLeaseJSON(r, true)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		_ = raw
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		var body request
		if err := decodeTunnelLeaseBody(raw, &body); err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		if !validPublisherWorkspaceField(raw, body.Workspace) {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: workspace must be a string", tunnellease.ErrInvalidInput))
			return
		}
		if body.Lease.OwnerSessionKind != "local_lease" && body.Lease.OwnerSessionKind != "foreground" {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: owner_session_kind must be local_lease or foreground", tunnellease.ErrInvalidInput))
			return
		}
		if body.Name != "" || body.Subdomain != "" || body.Region != "" || body.UDPOrigin != nil || body.Origin.PreserveHost != nil {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: a temporary tunnel serves one web address that Paperboat picks: it takes no name, subdomain, region, udp_origin or preserve_host", tunnellease.ErrInvalidInput))
			return
		}
		target := tunnellease.Target{Scheme: body.Origin.Scheme, Address: body.Origin.Address}
		if body.Origin.HostOverride != nil {
			target.HostHeader = *body.Origin.HostOverride
		}
		// A file tunnel is made only by sharing an Inbox file, which checks the file and its size.
		if target.Scheme == "file" {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: share an Inbox file with POST /v1/machines/{id}/inbox/{file_id}/share", tunnellease.ErrInvalidInput))
			return
		}
		requestContext, ok := tunnelLeaseRequestContext(w, r, raw, key, machineIdentities...)
		if !ok {
			return
		}
		bound, _, _, bindErr := BindWorkspaceSelector(r, body.Workspace, body.Workspace != nil || r.URL.Query().Has("workspace"))
		if bindErr != nil {
			writeTunnelLeaseError(w, r, fmt.Errorf("%w: %v", tunnellease.ErrInvalidInput, bindErr))
			return
		}
		r = bound
		result, err := service.Create(r.Context(), requestContext, tunnellease.CreateRequest{
			OwnerMachineID: body.Lease.OwnerMachineID, OwnerSessionID: body.Lease.OwnerSessionID, OwnerSessionKind: body.Lease.OwnerSessionKind, Target: target,
			AccessMode: body.AccessMode, ExpiresAt: body.ExpiresAt, Domains: body.Domains, IdempotencyKey: key, RequestHash: hash,
		})
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		writeLeaseCreateResult(w, result)
	}
}

// writeLeaseCreateResult answers a create with the temporary tunnel when it is ready, or its operation.
func writeLeaseCreateResult(w http.ResponseWriter, result tunnellease.CreateResult) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("ETag", result.ETag)
	// The operation ID is durable server metadata needed by a host to
	// resume its local carrier after an exact 200 replay. Keep it out of
	// the public tunnel resource and expose it on every create response.
	w.Header().Set("X-Paperboat-Operation-ID", result.Operation.ID)
	status := http.StatusAccepted
	var data any = result.Operation
	if result.Operation.State == "succeeded" {
		status = http.StatusOK
		data = result.Tunnel
	} else {
		w.Header().Set("Location", "/v1/operations/"+result.Operation.ID)
	}
	writeJSON(w, status, SuccessResponse{Data: data})
}

// tunnelLeaseRequestContext derives a host actor only from a verified proof.
// In particular, a CLI client session ID is never treated as a machine ID.
func tunnelLeaseRequestContext(w http.ResponseWriter, r *http.Request, body []byte, idempotencyKey string, machineIdentities ...machineRequestVerifier) (tunnelapi.RequestContext, bool) {
	identityHeader := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
	proofHeader := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof"))
	if identityHeader == "" && proofHeader == "" {
		return tunnelAPIRequestContext(w, r)
	}
	if len(machineIdentities) == 0 || machineIdentities[0] == nil {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "A signed host identity is required.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	bearer, bearerOK := bearerToken(r)
	if !bearerOK {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "A machine identity is required.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	proof, err := base64url.Decode(proofHeader)
	if err != nil || len(proof) == 0 {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	identity := identityHeader
	if identity != "" && identity != bearer {
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	if identity == "" {
		identity = bearer
	}
	claims, err := machineIdentities[0].VerifyMachineRequest(r.Context(), identity, proof, r.Method, r.URL.Path, body)
	if err != nil {
		writeLeaseMachineProofFailure(w, r, err)
		return tunnelapi.RequestContext{}, false
	}
	operationMatches := claims.OperationID == idempotencyKey
	if r.Method == http.MethodGet {
		operationMatches = claims.OperationID != ""
	}
	if claims.UserID == "" || claims.MachineID == "" || claims.InstallationGeneration < 1 || !operationMatches {
		logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", nil)
		writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
		return tunnelapi.RequestContext{}, false
	}
	if principal, ok := principalFromContext(r.Context()); ok && principal.User.ID != "" && principal.User.ID != claims.UserID {
		writeTunnelLeaseError(w, r, tunnelapi.ErrForbidden)
		return tunnelapi.RequestContext{}, false
	}
	bindSupportOwner(r.Context(), claims.UserID)
	scopes := []string{"tunnels:write"}
	if r.Method == http.MethodGet {
		scopes = []string{"tunnels:read"}
	}
	return tunnelapi.RequestContext{
		Actor: tunnelapi.Actor{
			AccountID: claims.UserID, ActorID: claims.UserID, MachineID: claims.MachineID, HostID: claims.MachineID,
			Role: "user", Scopes: scopes,
		},
		RequestID:     requestIDFromContext(r.Context()),
		CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
	}, true
}

func tunnelLeaseList(service TunnelLeaseAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		requestContext, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		filters, valid := readCursorInventoryQuery(w, r, []string{"allocating", "connecting", "ready", "owner_disconnected", "expired", "stopped", "active", "ended"}, "machine_id", "lifetime")
		if !valid {
			return
		}
		machineID, valid := readMachineIDFilter(w, r)
		if !valid {
			return
		}
		if r.URL.Query().Has("offset") {
			writeError(w, r, 400, "invalid_inventory_query", "Use cursor for this collection.")
			return
		}
		r = r.WithContext(workspace.WithInventoryFilters(r.Context(), workspace.InventoryFilters{Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: machineID}))
		limit, err := tunnelapi.PageLimit(r.URL.Query().Get("limit"))
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		page, err := service.List(r.Context(), requestContext, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}

func tunnelLeaseGet(service TunnelLeaseAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		requestContext, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		result, err := service.Get(r.Context(), requestContext, tunnelIDFromPath(r))
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}

func tunnelLeaseReadiness(service LeaseReadinessAPI, identities machineRequestVerifier) http.HandlerFunc {
	type request struct {
		OwnerMachineID  string `json:"owner_machine_id"`
		OwnerSessionID  string `json:"owner_session_id"`
		AllocationState string `json:"allocation_state"`
		EdgeState       string `json:"edge_state"`
		OriginState     string `json:"origin_state"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		// This route is authenticated by a renewable machine identity and its
		// request proof. It deliberately does not use the CLI DeviceService:
		// production hosts may have no browser/CLI client-session bearer at all.
		// A bearer is still required, and is either the machine identity itself
		// or the companion machine token used by the host runtime.
		bearer, bearerOK := bearerToken(r)
		if !bearerOK {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "unauthenticated", "A machine identity is required.", "unchanged", false, "run_on_authorized_host")
			return
		}
		if identities == nil {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_required", "A signed host identity is required.", "unchanged", false, "run_on_authorized_host")
			return
		}
		idempotencyKey, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		raw, _, err := readTunnelLeaseJSON(r, true)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		var body request
		if err := decodeTunnelLeaseBody(raw, &body); err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		proof, err := base64url.Decode(strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Proof")))
		if err != nil || len(proof) == 0 {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
			return
		}
		identity := strings.TrimSpace(r.Header.Get("X-Paperboat-Machine-Identity"))
		if identity != "" && identity != bearer {
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
			return
		}
		if identity == "" {
			identity = bearer
		}
		claims, err := identities.VerifyMachineRequest(r.Context(), identity, proof, r.Method, r.URL.Path, raw)
		if err != nil {
			writeLeaseMachineProofFailure(w, r, err)
			return
		}
		if claims.UserID == "" || claims.MachineID == "" || claims.InstallationGeneration < 1 || claims.OperationID != idempotencyKey {
			logHTTPRejection(r, http.StatusUnauthorized, "machine_identity_invalid", nil)
			writeTunnelAPIError(w, r, http.StatusUnauthorized, "machine_identity_invalid", "The signed host identity could not be verified.", "unchanged", false, "run_on_authorized_host")
			return
		}
		if claims.MachineID != strings.TrimSpace(body.OwnerMachineID) {
			writeTunnelLeaseError(w, r, tunnellease.ErrOwnerDenied)
			return
		}
		requestContext := tunnelapi.RequestContext{
			Actor: tunnelapi.Actor{
				AccountID: claims.UserID, ActorID: claims.UserID, MachineID: claims.MachineID, HostID: claims.MachineID,
				Role: "user", Scopes: []string{"tunnels:write"},
			},
			RequestID: requestIDFromContext(r.Context()), CorrelationID: serverdiagnostics.CorrelationID(r.Context()),
		}
		tunnelID := tunnelIDFromPath(r)
		expectedGeneration, err := tunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelID)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		result, err := service.ObserveMachineReadiness(r.Context(), requestContext, tunnelID, idempotencyKey, body.OwnerMachineID, body.OwnerSessionID, strings.TrimSpace(r.Header.Get(tunnelapi.IfMatchHeader)), expectedGeneration, body.AllocationState, body.EdgeState, body.OriginState)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}

// tunnelLeaseSetAccess changes who can open a running temporary tunnel; setting the mode it has changes nothing.
func tunnelLeaseSetAccess(service TunnelLeaseAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := readTunnelLeaseJSON(r, true)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		var body struct {
			AccessMode string `json:"access_mode"`
		}
		var fields map[string]json.RawMessage
		if err := errors.Join(decodeTunnelLeaseBody(raw, &body), decodeTunnelLeaseBody(raw, &fields)); err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		delete(fields, "access_mode")
		if len(fields) > 0 { // its name, address and end time go with its lease
			writeTunnelError(w, r, tunnelv1.ErrTemporary)
			return
		}
		requestContext, ok := tunnelAPIRequestContext(w, r)
		if !ok {
			return
		}
		result, err := service.SetAccess(r.Context(), requestContext, tunnelIDFromPath(r), body.AccessMode)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}

func tunnelLeaseStop(service TunnelLeaseAPI, machineIdentities ...machineRequestVerifier) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tunnelID := tunnelIDFromPath(r)
		generation, err := tunnelapi.ParseIfMatch(r.Header, "tunnel", tunnelID)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		key, err := tunnelapi.ParseIdempotencyKey(r.Header)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		raw, hash, err := readTunnelLeaseMutationJSON(r)
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			var body struct{}
			if err := decodeTunnelLeaseBody(raw, &body); err != nil {
				writeTunnelLeaseError(w, r, err)
				return
			}
		}
		requestContext, ok := tunnelLeaseRequestContext(w, r, raw, key, machineIdentities...)
		if !ok {
			return
		}
		result, err := service.Stop(r.Context(), requestContext, tunnelID, tunnellease.MutationRequest{
			ExpectedGeneration: generation, IdempotencyKey: key, RequestHash: hash,
		})
		if err != nil {
			writeTunnelLeaseError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store, no-transform")
		w.Header().Set("ETag", result.ETag)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: result.Tunnel})
	}
}

// readTunnelLeaseMutationJSON returns the exact bytes received on the wire
// for machine-proof verification while retaining the existing idempotency
// rule that an omitted body and an explicit {} have the same request hash.
func readTunnelLeaseMutationJSON(r *http.Request) ([]byte, [32]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		return nil, [32]byte{}, fmt.Errorf("%w: request body is too large or unreadable", tunnellease.ErrInvalidInput)
	}
	hashBody := raw
	if len(bytes.TrimSpace(hashBody)) == 0 {
		hashBody = []byte("{}")
	}
	hash, err := tunnelapi.RequestHash(hashBody)
	if err != nil {
		return raw, [32]byte{}, fmt.Errorf("%w: request JSON is invalid", tunnellease.ErrInvalidInput)
	}
	return raw, hash, nil
}

func readTunnelLeaseJSON(r *http.Request, required bool) ([]byte, [32]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		return nil, [32]byte{}, fmt.Errorf("%w: request body is too large or unreadable", tunnellease.ErrInvalidInput)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if required {
			return nil, [32]byte{}, fmt.Errorf("%w: request body is required", tunnellease.ErrInvalidInput)
		}
		// Optional mutation bodies have one semantic empty document. Hash the
		// canonical object so an omitted body and an explicit {} replay the
		// same durable idempotency record.
		raw = []byte("{}")
	}
	hash, err := tunnelapi.RequestHash(raw)
	if err != nil {
		return nil, [32]byte{}, fmt.Errorf("%w: request JSON is invalid", tunnellease.ErrInvalidInput)
	}
	return raw, hash, nil
}

func decodeTunnelLeaseBody(raw []byte, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: request body must be a JSON object", tunnellease.ErrInvalidInput)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%w: request body must match the temporary tunnel schema", tunnellease.ErrInvalidInput)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: request body must contain one JSON value", tunnellease.ErrInvalidInput)
	}
	return nil
}

func writeTunnelLeaseError(w http.ResponseWriter, r *http.Request, err error) {
	if expectedHTTPErrorOnly(err, workspace.ErrForbidden, workspace.ErrSSORequired) || expectedHTTPErrorOnly(err, workspace.ErrInvalid) {
		writeWorkspaceError(w, r, err)
		return
	}
	if dispatchErr := directLeaseDispatchError(err); dispatchErr != nil {
		writeLeaseDispatchError(w, r, err, dispatchErr)
		return
	}
	if writeTunnelLimitReached(w, r, err) {
		return
	}
	if expectedHTTPErrorOnly(err, tunnelv1.ErrDomainConflict, tunnelv1.ErrDomainQuarantined, workspacedomain.ErrNotCovered, workspacedomain.ErrNotVerified) {
		writeTunnelResourceError(w, r, err) // a custom hostname
		return
	}
	status := http.StatusServiceUnavailable
	code := "control_unavailable"
	message := "The tunnel service could not complete the request. Retry this read, or reuse the same Idempotency-Key for a mutation."
	outcome := "uncertain"
	retryable := true
	action := "retry"
	switch {
	case expectedHTTPErrorOnly(err, tunnelstore.ErrTeamSubscriptionRequired):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "team_subscription_required", "An active team subscription is required to publish in this workspace. Ask a team owner or admin to manage team billing, or select Personal and retry. No resource was created.", "unchanged", false, "manage_team_billing"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrSelfhostLeaseDomainRequired):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "tunnel_domain_required", "Self-hosted workspaces require a customer-owned tunnel domain. Configure a custom tunnel domain, or stop active publications and switch the workspace to managed edges.", "unchanged", false, "configure_tunnel_domain_or_pool"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIfMatchRequired):
		status, code, message, outcome, retryable, action = http.StatusPreconditionRequired, "if_match_required", "If-Match is required for this tunnel mutation.", "unchanged", false, "refresh_tunnel"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidETag):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_precondition", "The tunnel precondition is invalid.", "unchanged", false, "refresh_tunnel"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrInvalidCursor):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_cursor", "The tunnel pagination cursor is invalid.", "unchanged", false, "restart_pagination"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrIdempotencyRequired, tunnelapi.ErrInvalidIdempotency):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "idempotency_key_required", "A valid Idempotency-Key is required.", "unchanged", false, "retry_with_idempotency_key"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrLeasePublicationDenied):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "publication_not_granted", "Shared machine management does not allow public publication. Explicitly choose private or team access.", "unchanged", false, "choose_private_or_team"
	case expectedHTTPErrorOnly(err, tunnellease.ErrAccessOwnerOnly):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "tunnel_owner_required", "Only the person who shared this tunnel can open it to more people. You can make it private.", "unchanged", false, "ask_tunnel_owner"
	case expectedHTTPErrorOnly(err, tunnelapi.ErrForbidden, tunnelapi.ErrHostActorRequired, tunnellease.ErrOwnerDenied, tunnelstore.ErrOwnerNotFound):
		status, code, message, outcome, retryable, action = http.StatusForbidden, "forbidden", "You are not allowed to access this tunnel.", "unchanged", false, "authenticate_with_required_scope"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrNotFound):
		status, code, message, outcome, retryable, action = http.StatusNotFound, "tunnel_not_found", "The tunnel was not found.", "unchanged", false, "refresh"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrGenerationConflict):
		status, code, message, outcome, retryable, action = http.StatusPreconditionFailed, "generation_conflict", "The tunnel changed; refresh it and retry.", "unchanged", false, "refresh_tunnel"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrIdempotencyConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "idempotency_conflict", "Idempotency-Key conflicts with an earlier tunnel operation.", "unchanged", false, "retry_with_new_idempotency_key"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrHostnameModeConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_conflict", "This hostname already uses TLS pass-through on port 443. Remove the conflicting publication or choose another hostname.", "unchanged", false, "choose_different_hostname"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrConflict):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_conflict", "The tunnel could not be allocated without a conflict.", "unchanged", true, "retry"
	case expectedHTTPErrorOnly(err, tunnellease.ErrAttachmentNotReady, endpoints.ErrNotServing):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_not_ready", "The authenticated tunnel carrier is not ready yet.", "unchanged", true, "retry_readiness"
	case expectedHTTPErrorOnly(err, tunnelstore.ErrTunnelLeaseTerminal, tunnelstore.ErrTunnelLeaseExpired, tunnelstore.ErrTunnelLeaseDeadlineExceeded):
		status, code, message, outcome, retryable, action = http.StatusConflict, "tunnel_ended", "The tunnel has ended.", "unchanged", false, "create_new_tunnel"
	case expectedHTTPErrorOnly(err, tunnellease.ErrInvalidInput):
		status, code, message, outcome, retryable, action = http.StatusBadRequest, "invalid_request", "Tunnel request details are invalid.", "unchanged", false, "fix_request"
	}
	writeTunnelAPIErrorWithValues(w, r, status, code, message, outcome, retryable, action, err)
}

func directLeaseDispatchError(err error) (dispatch *leasedispatch.DispatchError) {
	defer func() {
		if recover() != nil {
			dispatch = nil
		}
	}()
	for depth := 0; err != nil && depth < 8; depth++ {
		if value, ok := err.(*leasedispatch.DispatchError); ok && value != nil {
			return value
		}
		if unrecorded, ok := err.(*tunnellease.DispatchRecordError); ok && unrecorded != nil {
			err = unrecorded.Dispatch
			continue
		}
		if _, joined := err.(interface{ Unwrap() []error }); joined {
			return nil
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil
		}
		err = wrapped.Unwrap()
	}
	return nil
}

func leaseDispatchCodeKnown(code string) bool {
	switch code {
	case "machine_unavailable", "machine_route_moving", "machine_unreachable", "route_resolution_failed", "route_unavailable", "lease_expired", "credential_mint_failed", "request_encoding_failed", "timeout", "canceled", "transport_failed", "remote_response_read_failed", "remote_invalid_response", "remote_uncertain", "remote_binding_mismatch", "remote_rejected":
		return true
	default:
		return false
	}
}

func leaseDispatchCodeUncertain(code string) bool {
	switch code {
	case "route_resolution_failed", "timeout", "canceled", "transport_failed", "remote_response_read_failed", "remote_invalid_response", "remote_uncertain", "remote_binding_mismatch":
		return true
	default:
		return false
	}
}

func writeLeaseDispatchError(w http.ResponseWriter, r *http.Request, err error, dispatch *leasedispatch.DispatchError) {
	if dispatch == nil || !leaseDispatchCodeKnown(dispatch.Code) {
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusInternalServerError, "internal_error", "control_unavailable", "The tunnel operation could not be completed. Inspect its operation status or contact support.", "uncertain", true, "inspect_operation", err)
		return
	}
	if dispatch.Uncertain || leaseDispatchCodeUncertain(dispatch.Code) {
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusServiceUnavailable, dispatch.Code, "control_unavailable", "The request may have reached the machine. Reuse the same Idempotency-Key to resume this operation, or inspect its status before starting another tunnel.", "uncertain", true, "inspect_operation", err)
		return
	}
	switch dispatch.Code {
	// Nothing reached the machine and the control plane is healthy: a machine or route state the caller
	// retries, never a 5xx (support_50a7f460: an edge restart answered 503).
	case "machine_unavailable":
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusConflict, dispatch.Code, "control_unavailable", "The selected machine was unavailable before the tunnel request was sent. Reconnect it, then create a new tunnel with a new Idempotency-Key.", "changed", false, "reconnect_machine", err)
	case "machine_route_moving":
		w.Header().Set("Retry-After", "2")
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusConflict, dispatch.Code, "control_unavailable", "The machine was moving to another edge and was not reached; this attempt is marked failed. Create the tunnel again in a few seconds with a new Idempotency-Key.", "changed", true, "retry", err)
	case "machine_unreachable":
		// Dial or TLS handshake failed before any request byte was sent (L41).
		// 409 skips the 5xx capture; a bad TLS config or dead edge ingress
		// would otherwise fail every temporary tunnel silently.
		captureSupportWarning(r, http.StatusConflict, dispatch.Code, sentry.NewStacktrace(), []any{"target_host", dispatch.TargetHost}, err)
		w.Header().Set("Retry-After", "2")
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusConflict, dispatch.Code, "control_unavailable", "The tunnel request was not sent: the machine or its edge could not be reached; this attempt is marked failed. Create the tunnel again in a few seconds with a new Idempotency-Key.", "changed", true, "retry", err)
	case "route_unavailable":
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusServiceUnavailable, dispatch.Code, "control_unavailable", "The selected machine route is unavailable. Refresh the machine connection, then create a new tunnel with a new Idempotency-Key.", "changed", false, "refresh_machine", err)
	case "lease_expired":
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusConflict, dispatch.Code, "control_unavailable", "The tunnel lease expired before dispatch. Create a new tunnel with a new Idempotency-Key.", "changed", false, "create_new_tunnel", err)
	case "remote_rejected":
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusBadGateway, dispatch.Code, "control_unavailable", "The machine rejected this tunnel request and the attempt is marked failed. Correct the machine-side issue, then create a new tunnel.", "changed", false, "check_machine", err)
	case "credential_mint_failed", "request_encoding_failed":
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusInternalServerError, dispatch.Code, "control_unavailable", "The control plane could not prepare the tunnel request. Contact support before starting another tunnel.", "changed", false, "contact_support", err)
	default:
		writeTunnelAPIErrorWithDiagnosticCode(w, r, http.StatusInternalServerError, "internal_error", "control_unavailable", "The tunnel operation could not be completed. Inspect its operation status or contact support.", "uncertain", true, "inspect_operation", err)
	}
}

func writeTunnelAPIErrorWithValues(w http.ResponseWriter, r *http.Request, status int, code, message, outcome string, retryable bool, action string, causes ...error) {
	writeTunnelAPIError(w, r, status, code, message, outcome, retryable, action, causes...)
}
