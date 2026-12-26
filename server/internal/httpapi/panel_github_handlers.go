package httpapi

import (
	"errors"
	"net/http"

	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
)

// registerPanelGitHub is the GitHub section of the admin panel of a self-hosted server: its GitHub App.
func registerPanelGitHub(mux *http.ServeMux, opts Options) {
	s := opts.GitHub
	admin := func(pattern string, run func(w http.ResponseWriter, r *http.Request, p principal) error) {
		mux.Handle(pattern, operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			if err := run(w, r, p); err != nil {
				writePanelGitHubError(w, r, err)
			}
		})))
	}
	admin("GET /v1/admin/settings/github", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := s.PanelApp(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("POST /v1/admin/settings/github/setups", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		var in struct {
			Organization string `json:"organization"`
			Everyone     bool   `json:"everyone"`
		}
		if !operatorSecretBody(w, r, 1024, &in) {
			return pbgithub.ErrAppInput
		}
		out, err := s.StartApp(r.Context(), operatorCookie(r), in.Organization, in.Everyone)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("POST /v1/admin/settings/github/app", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in struct {
			Code  string `json:"code"`
			State string `json:"state"`
		}
		if !operatorSecretBody(w, r, 2048, &in) {
			return pbgithub.ErrAppInput
		}
		if err := s.FinishApp(r.Context(), p.User.ID, operatorCookie(r), in.State, in.Code); err != nil {
			return err
		}
		return done(w)
	})
	admin("DELETE /v1/admin/settings/github/app", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.RemoveApp(r.Context(), p.User.ID); err != nil {
			return err
		}
		return done(w)
	})
}

func writePanelGitHubError(w http.ResponseWriter, r *http.Request, err error) {
	noStore(w)
	switch {
	case errors.Is(err, pbgithub.ErrAppInput):
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Check what you entered. An organization's name is the one in its GitHub address.")
	case errors.Is(err, pbgithub.ErrAppExpired):
		writeError(w, r, http.StatusConflict, "github_app_expired", "This took too long, was used already or was started in another browser. Start again.")
	case errors.Is(err, pbgithub.ErrAppExists):
		writeError(w, r, http.StatusConflict, "github_app_exists", "This server has a GitHub App already. Remove it first.")
	case errors.Is(err, pbgithub.ErrAppSecond):
		writeError(w, r, http.StatusConflict, "github_app_exists", "Another admin made this server's GitHub App first. The app you just made is not used; you can delete it on GitHub.")
	case errors.Is(err, pbgithub.ErrAppFromFile):
		writeError(w, r, http.StatusConflict, "github_app_in_settings_file", "The GitHub App is set in the server's settings file. Change it there.")
	case errors.Is(err, pbgithub.ErrAppNone):
		writeError(w, r, http.StatusNotFound, "github_app_not_found", "This server has no GitHub App.")
	case errors.Is(err, pbgithub.ErrAppRefused):
		writeError(w, r, http.StatusConflict, "github_app_refused", "GitHub did not hand over the app. Delete it on GitHub if it is there, then start again.", err)
	case errors.Is(err, pbgithub.ErrClientNotConfigured):
		writeError(w, r, http.StatusConflict, "github_app_unavailable", "This server does not know its console's or admin panel's address.")
	default:
		writeError(w, r, http.StatusServiceUnavailable, "github_unavailable", "GitHub could not be asked. Try again in a moment.", err)
	}
}
