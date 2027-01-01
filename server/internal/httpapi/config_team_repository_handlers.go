package httpapi

import (
	"encoding/json"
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
		if err := service.ConnectTeamRepository(r.Context(), p.User.ID, r.PathValue("team_id"), r.PathValue("repository_id"), ""); err != nil {
			writeTeamConfigRepositoryError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// teamConfigRepositoryConnectToken connects the repository a pasted access token reads, on a server without a GitHub app.
// The token is never answered, logged or put in an error.
func teamConfigRepositoryConnectToken(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	type request struct {
		Token string `json:"token"`
		// RepositoryID: the token is a new one for this repository.
		RepositoryID string `json:"repository_id"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		var body request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Token == "" {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Request body must carry the access token.")
			return
		}
		if err := service.ConnectTeamRepository(r.Context(), p.User.ID, r.PathValue("team_id"), body.RepositoryID, body.Token); err != nil {
			writeTeamConfigRepositoryError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// teamConfigRepositoryConnectAddress connects a repository by its address. The server gets no credentials for it and does
// not ask it anything: each machine reads it with its own.
func teamConfigRepositoryConnectAddress(service *controlplane.ConfigAssignmentService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		var in struct {
			ExternalRef string `json:"external_ref"`
			DisplayName string `json:"display_name"`
			Branch      string `json:"branch"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if err := service.ConnectTeamRepositoryAddress(r.Context(), p.User.ID, r.PathValue("team_id"), in.ExternalRef, in.DisplayName, in.Branch); err != nil {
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

const (
	configRepositoryAddressMessage   = "The address must be an HTTPS or SSH address or a full path, without a password or token in it. Check the name and branch too."
	configRepositoryNameTakenMessage = "Another connected repository has this name, and files name a repository by it. Give this one another name, or remove the other."
)

func writeTeamConfigRepositoryError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, controlplane.ErrAssignmentForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", "Only owners and admins of the team manage its repositories.")
	case errors.Is(err, controlplane.ErrAssignmentInvalid):
		writeError(w, r, http.StatusBadRequest, "validation_failed", configRepositoryAddressMessage)
	case errors.Is(err, controlplane.ErrRepositoryNameTaken):
		writeError(w, r, http.StatusConflict, "repository_name_taken", configRepositoryNameTakenMessage)
	case errors.Is(err, controlplane.ErrTeamRepositoryLimit):
		writeError(w, r, http.StatusConflict, "team_repository_limit", "The team has the most repositories it can connect. Remove one first.")
	case errors.Is(err, controlplane.ErrAssignmentUnavailable), errors.Is(err, pbgithub.ErrTeamConnectionsUnavailable):
		writeError(w, r, http.StatusConflict, "team_repositories_unavailable", "This server cannot connect repositories for teams: its GitHub App key is not set.")
	case errors.Is(err, pbgithub.ErrClientNotConfigured):
		NotOnThisServer(w, r)
	case writeGitHubTokenRefusal(w, r, err, "Read-only"):
	case errors.Is(err, pbgithub.ErrTokenManyRepositories):
		writeError(w, r, http.StatusBadRequest, "github_token_many_repositories", "This token reaches more than one private repository. On GitHub, set Repository access to Only select repositories, with only the team's config repository.")
	case errors.Is(err, pbgithub.ErrTokenOtherRepository):
		writeError(w, r, http.StatusBadRequest, "github_token_other_repository", "This token is for another repository. On GitHub, set Repository access to Only select repositories, with the repository you are reconnecting.")
	case errors.Is(err, pbgithub.ErrTokenWrites):
		writeError(w, r, http.StatusBadRequest, "github_token_writes", "This token can change the repository. On GitHub, set the Contents permission to Read-only, and Administration to No access.")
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
