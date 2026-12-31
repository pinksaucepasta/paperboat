package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// teamSyncRequests lists the teams that want to sync their config to the person's own machines.
func teamSyncRequests(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		items, err := service.TeamSyncRequests(r.Context(), p.User.ID)
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Config sync requests could not be loaded.", err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"items": items}})
	}
}

// teamSyncAnswer accepts or declines a team's request on one's own machine.
func teamSyncAnswer(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok || p.MCP || p.APIToken != nil || p.Client != nil && (p.Client.APITokenID != "" || p.Client.RecipeID != "") {
			writeError(w, r, http.StatusForbidden, "forbidden", "Only you can answer a team's request, signed in yourself.")
			return
		}
		var in struct {
			RepositoryID string `json:"repository_id"`
			Accept       *bool  `json:"accept"`
		}
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if in.Accept == nil {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Say whether you accept.")
			return
		}
		err := service.AnswerTeamSync(r.Context(), p.User.ID, r.PathValue("machine_id"), in.RepositoryID, *in.Accept)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, controlplane.ErrAssignmentForbidden):
			writeError(w, r, http.StatusNotFound, "not_found_or_forbidden", "The machine was not found, or is not yours.")
		case errors.Is(err, workspace.ErrSSORequired):
			writeWorkspaceError(w, r, err)
		case errors.Is(err, controlplane.ErrAssignmentConflict):
			writeError(w, r, http.StatusConflict, "version_conflict", "The team's request changed meanwhile. Reload and look at it again.")
		default:
			writeError(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Your answer could not be saved. Try again.", err)
		}
	}
}
