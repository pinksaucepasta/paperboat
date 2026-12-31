package httpapi

import (
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
)

type configRepositoryResponse struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	ExternalRef string `json:"external_ref"`
	DisplayName string `json:"display_name"`
	State       string `json:"state"`
	// Filled for listed repositories only (GET /v1/config-repositories).
	MachineCount int `json:"machine_count"`
	// TeamID is the team whose GitHub connection reads the repository; empty for the owner's own.
	TeamID string `json:"team_id,omitempty"`
}

type configAssignmentResponse = configsync.Assignment

func repositoryResponse(item dbsqlc.ControlConfigRepository) configRepositoryResponse {
	return configRepositoryResponse{ID: item.ID, Provider: item.Provider, ExternalRef: item.ExternalRef, DisplayName: item.DisplayName, State: item.State, TeamID: controlplane.ConfigRepositoryTeam(item)}
}
func assignmentResponse(item dbsqlc.ControlConfigAssignment) configAssignmentResponse {
	var repo, warning *string
	if item.RepositoryID.Valid {
		value := item.RepositoryID.String
		repo = &value
	}
	if item.WarningRevision.Valid {
		value := item.WarningRevision.String
		warning = &value
	}
	pull := repo
	if item.Mode == controlplane.ConfigModePushOnly {
		pull = nil
	}
	var push *string
	if item.PushRepositoryID.Valid {
		value := item.PushRepositoryID.String
		push = &value
	}
	return configAssignmentResponse{ID: item.ID, MachineID: item.MachineID, EnvironmentID: item.EnvironmentID, PullRepositoryID: pull, PushRepositoryID: push, AutomaticUpdates: item.AutomaticUpdates, Mode: item.Mode, ConsentState: item.ConsentState, WarningRevision: warning, Version: item.Version, ConfigurationRevision: item.ConfigurationRevision, PathRules: controlplane.ConfigAssignmentRules(item.PathRules), RepositoryBindings: controlplane.ConfigAssignmentBindings(item.RepositoryBindings), Source: item.Source}
}

func writeConfigAssignmentFailure(w http.ResponseWriter, r *http.Request, err error, message string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, controlplane.ErrAssignmentRepositoryRefused):
		writeError(w, r, http.StatusConflict, configRepositoryRefusedCode, configRepositoryRefusedMessage)
		return true
	case errors.Is(err, controlplane.ErrRepositoryNameTaken):
		writeError(w, r, http.StatusConflict, "repository_name_taken", configRepositoryNameTakenMessage)
		return true
	case errors.Is(err, controlplane.ErrAssignmentTeamReadOnly):
		writeError(w, r, http.StatusConflict, "repository_read_only", "A team's repository is read only: this machine takes its files from it and writes nothing back. Use the mode pull_only.")
		return true
	}
	if errors.Is(err, controlplane.ErrAssignmentUnavailable) ||
		!errors.Is(err, controlplane.ErrAssignmentInvalid) &&
			!errors.Is(err, controlplane.ErrAssignmentConflict) &&
			!errors.Is(err, controlplane.ErrAssignmentForbidden) {
		writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", message, err)
		return true
	}
	return false
}

func configRepositories(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		query, valid := readInventoryQuery(w, r, []string{"active"}, false)
		if !valid {
			return
		}
		items, total, err := service.RepositoryInventory(r.Context(), p.User.ID, query.Q, query.State, query.Owner, query.Limit, query.Offset)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Repositories could not be listed.") {
				return
			}
			writeError(w, r, 400, "validation_failed", "Repositories could not be listed.")
			return
		}
		out := make([]configRepositoryResponse, 0, len(items))
		for _, item := range items {
			response := repositoryResponse(item.ControlConfigRepository)
			response.MachineCount = item.MachineCount
			out = append(out, response)
		}
		writeJSON(w, 200, SuccessResponse{Data: paging.ByOffset(out, query.Limit, query.Offset, total)})
	}
}

func configRepositoryCandidates(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		query, valid := readCursorInventoryQuery(w, r, nil)
		if !valid {
			return
		}
		if query.Q != "" || query.Owner != "" || r.URL.Query().Has("offset") {
			writeError(w, r, 400, "invalid_inventory_query", "Use cursor and limit between 1 and 200.")
			return
		}
		page, err := service.RepositoryCandidateInventory(r.Context(), p.User.ID, r.URL.Query().Get("cursor"), query.Limit)
		if errors.Is(err, pbgithub.ErrNotConnected) {
			writeError(w, r, http.StatusConflict, "github_required", "Connect GitHub before listing repositories.")
			return
		}
		if errors.Is(err, pbgithub.ErrRepoNotFound) {
			writeError(w, r, http.StatusBadRequest, "invalid_inventory_query", "This cursor is not valid. Start again without one.")
			return
		}
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Repository candidates are unavailable.") {
				return
			}
			writeError(w, r, http.StatusBadRequest, "repository_candidates_unavailable", "Repository candidates are unavailable.")
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: page})
	}
}

func configRepositoryConnect(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		var in struct {
			Provider    string `json:"provider"`
			ExternalRef string `json:"external_ref"`
			DisplayName string `json:"display_name"`
			Branch      string `json:"branch"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		item, err := service.ConnectRepository(r.Context(), p.User.ID, in.Provider, in.ExternalRef, in.DisplayName, in.Branch)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Repository is temporarily unavailable.") {
				return
			}
			message := configRepositoryAddressMessage
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				message = "This repository is connected with another branch. Disconnect it first, then connect it with the new one."
			}
			writeError(w, r, 400, "validation_failed", message)
			return
		}
		writeJSON(w, 201, SuccessResponse{Data: repositoryResponse(item)})
	}
}

func configRepositoryDisconnect(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if err := service.DisconnectRepository(r.Context(), p.User.ID, r.PathValue("repository_id")); err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Configuration repository could not be disconnected.") {
				return
			}
			writeError(w, r, http.StatusNotFound, "not_found_or_forbidden", "Configuration repository was not found or is unavailable.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func configAssignmentGet(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		item, err := service.Assignment(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, controlplane.ErrAssignmentForbidden) {
			writeError(w, r, 404, "not_found_or_forbidden", "Machine was not found or is unavailable.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "configuration_unavailable", "Configuration assignment could not be checked. Retry when the control plane is available.", err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: assignmentResponse(item)})
	}
}

// configMachineRule answers which workspace policy config_sync rule picks the machine's
// repository (GET /v1/machines/{machine_id}/config-rule).
func configMachineRule(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		view, err := service.MachineRule(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if errors.Is(err, controlplane.ErrAssignmentForbidden) {
			writeError(w, r, 404, "not_found_or_forbidden", "Machine was not found or is unavailable.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "configuration_unavailable", "Config sync rules could not be checked. Retry when the control plane is available.", err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: view})
	}
}

func configAssignmentSet(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		var in struct {
			PullRepositoryID      string                                 `json:"pull_repository_id"`
			PushRepositoryID      string                                 `json:"push_repository_id"`
			AutomaticUpdates      bool                                   `json:"automatic_updates"`
			Mode                  string                                 `json:"mode"`
			WarningRevision       string                                 `json:"warning_revision"`
			ConfigurationRevision string                                 `json:"configuration_revision"`
			ExpectedVersion       int64                                  `json:"expected_version"`
			PathRules             []controlplane.ConfigPathRule          `json:"path_rules"`
			RepositoryBindings    []controlplane.ConfigRepositoryBinding `json:"repository_bindings"`
			Source                string                                 `json:"source"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if in.Source == "" {
			in.Source = controlplane.ConfigSourceMachine
		}
		item, err := service.ConfigureProjection(r.Context(), p.User.ID, r.PathValue("machine_id"), in.PullRepositoryID, in.PushRepositoryID, in.Mode, in.AutomaticUpdates, in.WarningRevision, in.ExpectedVersion, in.PathRules, in.RepositoryBindings, in.ConfigurationRevision, in.Source)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Config assignment could not be changed.") {
				return
			}
			status, code := 400, "validation_failed"
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				status, code = 409, "version_conflict"
			}
			if errors.Is(err, controlplane.ErrAssignmentForbidden) {
				status, code = 404, "not_found_or_forbidden"
			}
			writeError(w, r, status, code, "Config assignment could not be changed.")
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: assignmentResponse(item)})
	}
}

func configConsent(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		var in struct {
			WarningRevision string `json:"warning_revision"`
			ExpectedVersion int64  `json:"expected_version"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		item, err := service.AcceptConsent(r.Context(), p.User.ID, r.PathValue("machine_id"), strings.TrimSpace(in.WarningRevision), in.ExpectedVersion)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Config consent could not be accepted.") {
				return
			}
			status, code := 400, "validation_failed"
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				status, code = 409, "version_conflict"
			}
			if errors.Is(err, controlplane.ErrAssignmentForbidden) {
				status, code = 404, "not_found_or_forbidden"
			}
			writeError(w, r, status, code, "Config consent could not be accepted.")
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: assignmentResponse(item)})
	}
}

func configWarning(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		facts, err := service.Warning(r.Context(), p.User.ID, r.PathValue("machine_id"))
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Configuration warning is temporarily unavailable.") {
				return
			}
			writeError(w, r, http.StatusNotFound, "not_found_or_forbidden", "Configuration warning is unavailable.")
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: facts})
	}
}

func configConsentRemove(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		expectedVersion, _ := strconv.ParseInt(r.URL.Query().Get("expected_version"), 10, 64)
		item, err := service.RemoveConsent(r.Context(), p.User.ID, r.PathValue("machine_id"), expectedVersion)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Configuration consent could not be removed.") {
				return
			}
			status, code := http.StatusBadRequest, "consent_remove_failed"
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				status, code = http.StatusConflict, "version_conflict"
			} else if errors.Is(err, controlplane.ErrAssignmentForbidden) {
				status, code = http.StatusNotFound, "not_found_or_forbidden"
			}
			writeError(w, r, status, code, "Configuration consent could not be removed.")
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: assignmentResponse(item)})
	}
}

func configAssignmentClear(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		v, _ := strconv.ParseInt(r.URL.Query().Get("expected_version"), 10, 64)
		if err := service.Clear(r.Context(), p.User.ID, r.PathValue("machine_id"), v); err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Config assignment could not be cleared.") {
				return
			}
			status, code := 400, "assignment_clear_failed"
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				status = 409
			} else if errors.Is(err, controlplane.ErrAssignmentForbidden) {
				status, code = 404, "not_found_or_forbidden"
			}
			writeError(w, r, status, code, "Config assignment could not be cleared.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func configPullRevisionApprove(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		var in struct {
			RemoteRevision  string `json:"remote_revision"`
			ExpectedVersion int64  `json:"expected_version"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		item, err := service.ApprovePullRevision(r.Context(), p.User.ID, r.PathValue("machine_id"), in.RemoteRevision, in.ExpectedVersion)
		if err != nil {
			if writeConfigAssignmentFailure(w, r, err, "Configuration revision approval is temporarily unavailable.") {
				return
			}
			status, code := 400, "validation_failed"
			if errors.Is(err, controlplane.ErrAssignmentConflict) {
				status, code = 409, "stale_revision"
			}
			if errors.Is(err, controlplane.ErrAssignmentForbidden) {
				status, code = 404, "not_found_or_forbidden"
			}
			writeError(w, r, status, code, "Configuration revision approval could not be recorded.")
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: assignmentResponse(item)})
	}
}

func configRepositoryGet(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, 401, "unauthenticated", "Authentication is required.")
			return
		}
		item, err := service.Repository(r.Context(), p.User.ID, r.PathValue("repository_id"))
		if errors.Is(err, controlplane.ErrAssignmentForbidden) {
			writeError(w, r, 404, "not_found_or_forbidden", "Repository was not found.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "configuration_unavailable", "Repository could not be loaded.", err)
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"id": item.ID, "provider": item.Provider, "external_ref": item.ExternalRef, "display_name": item.DisplayName, "state": item.State, "default_branch": item.DefaultBranch.String, "observed_revision": item.ObservedRevision.String, "version": item.Version}})
	}
}
