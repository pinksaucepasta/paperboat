package routes

import (
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

// The page behind a team's setup link (teamidentity.setup_link). Its visitor is nobody here: the link's token gives a cookie,
// and the cookie opens these routes only. They name no team, so the link cannot reach another one. Limited per network
// (httpapi signInLimited), writes only from the console.
func registerSetupLink(mux *http.ServeMux, opts httpapi.Options, s *teamidentity.Service) {
	origins := opts.Config.HTTP.TrustedBrowserOrigins()
	fromConsole := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			if from := r.Header.Values("Origin"); r.Method != http.MethodGet && (len(from) != 1 || !slices.Contains(origins, from[0])) {
				writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("POST /v1/setup-link", fromConsole(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"token"`
		}
		if !smallJSON(w, r, &in) || in.Token == "" || len(in.Token) > 128 {
			writeTeamIdentityError(w, r, teamidentity.ErrSetupLinkEnded)
			return
		}
		session, visit, err := s.OpenSetupLink(r.Context(), in.Token)
		if err != nil {
			writeTeamIdentityError(w, r, err)
			return
		}
		opts.Auth.SetSetupCookie(w, session)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: visit})
	}))
	handle := func(pattern string, run func(w http.ResponseWriter, r *http.Request, setup teamidentity.Setup)) {
		mux.HandleFunc(pattern, fromConsole(func(w http.ResponseWriter, r *http.Request) {
			setup, err := s.SetupOf(r.Context(), opts.Auth.SetupCookie(r))
			if err != nil {
				writeTeamIdentityError(w, r, err)
				return
			}
			// The browser has one cookie: a page of the link before must not write into this one's team.
			if r.URL.Path != "/v1/setup-link" && r.URL.Query().Get("team") != setup.Team {
				writeTeamIdentityError(w, r, teamidentity.ErrSetupOtherTeam)
				return
			}
			run(w, r.WithContext(setup.Context(r.Context())), setup)
		}))
	}
	handle("GET /v1/setup-link", func(w http.ResponseWriter, r *http.Request, _ teamidentity.Setup) {
		visit, err := s.SetupVisit(r.Context())
		if err != nil {
			writeTeamIdentityError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: visit})
	})
	handle("POST /v1/setup-link/finish", func(w http.ResponseWriter, r *http.Request, _ teamidentity.Setup) {
		if err := s.FinishSetup(r.Context()); err != nil {
			writeTeamIdentityError(w, r, err)
			return
		}
		opts.Auth.ClearSetupCookie(w)
		w.WriteHeader(http.StatusNoContent)
	})
	handle("POST /v1/setup-link/identity/oidc/test", func(w http.ResponseWriter, r *http.Request, setup teamidentity.Setup) {
		address, browser, err := s.StartTest(r.Context(), setup.Maker, setup.Team)
		if err != nil {
			writeTeamIdentityError(w, r, err)
			return
		}
		opts.Auth.SetOAuthStateCookie(w, browser)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"url": address}})
	})
	// What the link may do of the team's own routes, and nothing else: no removing, no rules, no log, no people.
	for pattern, action := range map[string]string{
		"GET /v1/setup-link/identity":                          "status",
		"POST /v1/setup-link/identity/portal":                  "portal",
		"PUT /v1/setup-link/identity/oidc":                     "oidc",
		"POST /v1/setup-link/identity/domains":                 "domain",
		"POST /v1/setup-link/identity/domains/{domain}/verify": "domain_verify",
		"PUT /v1/setup-link/identity/google":                   "google",
		"POST /v1/setup-link/identity/scim/tokens":             "scim_token",
	} {
		handle(pattern, func(w http.ResponseWriter, r *http.Request, setup teamidentity.Setup) {
			serveTeamIdentity(w, r, s, action, setup.Maker, setup.Team)
		})
	}
}
