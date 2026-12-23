package httpapi

import (
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
)

func teamConfigRepositories(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		items, err := service.TeamRepositories(r.Context(), p.User.ID, r.PathValue("team_id"))
		if err != nil {
			writeTeamConfigRepositoryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"items": items}})
	}
}

func teamConfigRepositoryConnect(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		if err := service.ConnectTeamRepository(r.Context(), p.User.ID, r.PathValue("team_id"), r.PathValue("repository_id")); err != nil {
			writeTeamConfigRepositoryError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func teamConfigRepositoryDisconnect(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		if err := service.DisconnectTeamRepository(r.Context(), p.User.ID, r.PathValue("team_id"), r.PathValue("repository_id")); err != nil {
			writeTeamConfigRepositoryError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeTeamConfigRepositoryError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, controlplane.ErrAssignmentForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", "Only owners and admins of the team manage its GitHub repositories.")
	case errors.Is(err, controlplane.ErrTeamRepositoryLimit):
		writeError(w, r, http.StatusConflict, "team_repository_limit", "The team has the most repositories it can connect. Remove one first.")
	case errors.Is(err, controlplane.ErrAssignmentUnavailable), errors.Is(err, pbgithub.ErrTeamConnectionsUnavailable):
		writeError(w, r, http.StatusConflict, "team_repositories_unavailable", "This server cannot connect repositories for teams: its GitHub App key is not set.")
	case writeGitHubAppNotInstalled(w, r, err):
	case errors.Is(err, pbgithub.ErrNotConnected), errors.Is(err, pbgithub.ErrMissingScopes):
		writeError(w, r, http.StatusConflict, "github_not_connected", "Connect your own GitHub account first. It shows GitHub that the repository is yours to give.")
	case errors.Is(err, pbgithub.ErrRepositoryAdminRequired):
		writeError(w, r, http.StatusConflict, "repository_admin_required", "You can give the team only repositories you are an admin of on GitHub.")
	case errors.Is(err, pbgithub.ErrRepoNotPrivate):
		writeError(w, r, http.StatusConflict, "repository_not_private", "The repository is public. Config sync uses private repositories only.")
	case errors.Is(err, pbgithub.ErrRepoNotFound), errors.Is(err, pbgithub.ErrRepositoryUnreachable):
		writeError(w, r, http.StatusConflict, "repository_unavailable", "GitHub does not give the Paperboat app access to this repository. Add it to the app on GitHub, then try again.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "github_unavailable", "GitHub could not be asked. Try again in a moment.", err)
	}
}
