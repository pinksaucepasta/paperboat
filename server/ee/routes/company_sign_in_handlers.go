package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Signing in to a team at its company (teamidentity.company_signin). Whoever opens the team's link may be nobody here yet, so
// the routes are open: limited per network (httpapi signInLimited), writes only from the console, bound to the browser by a cookie.

type refusal struct {
	status        int
	code, message string
}

var companyRefusals = map[error]refusal{
	teamidentity.ErrNeedsPlan:         {409, "sso_needs_plan", "This needs a paid Team plan. Choose one in Billing first."},
	teamidentity.ErrAdminGroup:        {403, "admin_group_owner_only", "A group makes its members admins, so only the owner can change this."},
	teamidentity.ErrNeedsSAMLAddon:    {409, "sso_needs_saml_addon", "SAML needs the SAML add-on. Add it in Billing first."},
	teamidentity.ErrDomain:            {400, "company_domain_invalid", "Enter your company's domain, such as company.com."},
	teamidentity.ErrDomainTaken:       {409, "company_domain_taken", "Another team has proved this domain. A domain belongs to one team."},
	teamidentity.ErrDomainRecord:      {409, "company_domain_record_missing", "The TXT record was not found yet. Check the name and the value; a new record can take a few minutes."},
	teamidentity.ErrDomainLookup:      {409, "company_domain_lookup_failed", "The domain's name servers did not answer. Try again in a minute."},
	teamidentity.ErrDomainMissing:     {409, "company_domain_missing", "Verify a domain first."},
	teamidentity.ErrSAMLActive:        {409, "company_saml_active", "The team signs in with SAML. Remove that connection first."},
	teamidentity.ErrOIDCActive:        {409, "company_oidc_active", "The team signs in with OpenID Connect. Remove that provider first."},
	teamidentity.ErrStillRequired:     {409, "company_still_required", "The team requires its company sign-in. Turn Require SSO off first."},
	teamidentity.ErrOneReviewAtATime:  {409, "company_one_review", "Change Require SSO and private accounts one after the other."},
	teamidentity.ErrNoCompanyProvider: {404, "company_sign_in_off", "This team has no company sign-in."},
	teamidentity.ErrNoDomainSignIn:    {404, "company_sign_in_off", "No company sign-in is set up for this address."},
	teamidentity.ErrSetupLinkEnded:    {410, "setup_link_ended", "This link has expired or was cancelled. Ask whoever sent it to you for a new one."},
	teamidentity.ErrSetupLinkSoon:     {409, "setup_link_soon", "A setup link was made a moment ago. Wait a minute, then make another one."},
	teamidentity.ErrSetupNotDone:      {409, "setup_not_done", "Nothing is set up yet. Finish the company sign-in or the directory first."},
	teamidentity.ErrSetupOwnerOnly:    {409, "setup_link_owner_only", "The team already uses this. Its owner or an admin changes it in Paperboat."},
	teamidentity.ErrSetupOtherTeam:    {409, "setup_link_other_team", "Another team’s setup link was opened in this browser. Open this team’s link again."},
	oidclogin.ErrInvalid:              {400, "company_provider_invalid", "Check the provider's address, the client ID and the client secret."},
	oidclogin.ErrUnreachable:          {409, "company_provider_unreachable", "The provider did not answer at this address. Check the address; it must be reachable from the internet."},
	oidclogin.ErrRefused:              {401, "company_provider_refused", "The company's sign-in did not confirm who you are. Try again; if it stays, the team's admin checks the client ID and the client secret."},
	oidclogin.ErrExpired:              {401, "company_sign_in_expired", "This sign-in took too long or was opened in another browser. Start again."},
	teamidentity.ErrNoAccess:          {403, "company_no_access", "You have no access to this team. Ask one of its admins for an invitation."},
	teamidentity.ErrAccessOff:         {403, "company_access_off", "Your company turned off your access to this team. If that is a mistake, ask its IT team."},
	teamidentity.ErrWorkOnly:          {403, "company_work_only", "This team only allows work accounts."},
	teamidentity.ErrNoEmail:           {403, "company_no_email", "The company's sign-in gave no confirmed work address. The team's admin adds the e-mail address to what the provider sends."},
	teamidentity.ErrNotCompanyAddress: {403, "company_not_company_address", "This address is not in one of the team's domains. Use your work account."},
	teamidentity.ErrDomainLapsed:      {409, "company_domain_lapsed", "The DNS record that proves the team's domain is gone. The team's admin adds it again."},
	teamidentity.ErrConnectedElse:     {409, "company_connected_elsewhere", "This work account is connected to another Paperboat account in this team. Sign in with that one."},
	teamidentity.ErrOtherCompanyUser:  {409, "company_other_user", "Your Paperboat account is connected to another work account in this team."},
}

func companyRefusal(err error) (refusal, bool) {
	for known, answer := range companyRefusals {
		if errors.Is(err, known) {
			return answer, true
		}
	}
	return refusal{}, false
}

func writeCompanySignInError(w http.ResponseWriter, r *http.Request, err error) {
	noStore(w)
	var full *teams.LimitError
	var first *teamidentity.AccountFirstError
	switch {
	case errors.As(err, &first):
		var details map[string]any
		if first.Email != "" {
			details = map[string]any{"email": first.Email}
		}
		writeErrorDetails(w, r, 409, "company_account_first", "You already have a Paperboat account. Sign in to it first, then to your company.", details)
	case errors.Is(err, auth.ErrAccountBanned), errors.Is(err, auth.ErrIPBlocked), errors.Is(err, emailpolicy.ErrInvalid):
		httpapi.WriteSignInFailure(w, r, err)
	case errors.Is(err, auth.ErrAccountExists):
		writeError(w, r, 409, "account_exists", "Another spelling of this address has an account already. Sign in with that one.")
	case errors.Is(err, auth.ErrUnauthenticated):
		writeError(w, r, 401, "unauthenticated", "Authentication is required.")
	case errors.Is(err, auth.ErrCSRF):
		writeError(w, r, 403, "csrf_failed", "This page is out of date. Reload it and try again.")
	case errors.Is(err, teams.ErrSuspended):
		writeError(w, r, 409, "team_suspended", "This team is suspended. Its owner can contact support.")
	case errors.As(err, &full):
		writeError(w, r, 409, "team_limit", "The team is full. Ask its admin to remove somebody first.")
	case errors.Is(err, teamidentity.ErrInvalid):
		writeError(w, r, 400, "invalid_request", "Check what you entered.")
	default:
		writeTeamIdentityError(w, r, err)
	}
}

func smallJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into) == nil
}

func registerCompanySignIn(mux *http.ServeMux, opts httpapi.Options, s *teamidentity.Service) {
	s.ConfigureAuth(opts.Auth)
	origins := opts.Config.HTTP.TrustedBrowserOrigins()
	signedIn := func(ctx context.Context, r *http.Request) (string, error) {
		user, _, err := opts.Auth.AuthenticateRequest(ctx, r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			return "", nil
		}
		return user.ID, err
	}
	handle := func(pattern string, run func(w http.ResponseWriter, r *http.Request, team string) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if from := r.Header.Values("Origin"); r.Method != http.MethodGet && (len(from) != 1 || !slices.Contains(origins, from[0])) {
				writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
				return
			}
			out, err := run(w, r, r.PathValue("team_id"))
			if err != nil {
				writeCompanySignInError(w, r, err)
				return
			}
			noStore(w)
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		})
	}
	handle("GET /v1/auth/teams", func(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
		team, err := s.TeamOfDomain(r.Context(), r.URL.Query().Get("domain"))
		return map[string]string{"team_id": team}, err
	})
	handle("GET /v1/auth/teams/{team_id}", func(_ http.ResponseWriter, r *http.Request, team string) (any, error) {
		user, err := signedIn(r.Context(), r)
		if err != nil {
			return nil, err
		}
		return s.Entrance(r.Context(), team, user, r.URL.Query().Get("invitation"))
	})
	handle("POST /v1/auth/teams/{team_id}/start", func(w http.ResponseWriter, r *http.Request, team string) (any, error) {
		var in struct {
			Account    string `json:"account"`
			Invitation string `json:"invitation"`
		}
		if !smallJSON(w, r, &in) {
			return nil, teamidentity.ErrInvalid
		}
		var user string
		if in.Account == teamidentity.AccountThis {
			var err error
			if user, err = signedIn(r.Context(), r); err != nil {
				return nil, err
			}
			if user == "" {
				return nil, auth.ErrUnauthenticated
			}
			if err = opts.Auth.ValidateCSRF(r.Context(), r); err != nil {
				return nil, err
			}
		}
		if in.Account == teamidentity.AccountWork {
			if organization, err := s.SAMLOrganization(r.Context(), team); err != nil || organization != "" {
				return map[string]string{"organization": organization}, err
			}
		}
		address, browser, err := s.StartCompanySignIn(r.Context(), team, in.Account, user, in.Invitation)
		if err != nil {
			return nil, err
		}
		opts.Auth.SetOAuthStateCookie(w, browser)
		return map[string]string{"url": address}, nil
	})
	handle("POST /v1/auth/teams/{team_id}/callback", func(w http.ResponseWriter, r *http.Request, team string) (any, error) {
		var in struct {
			Code  string `json:"code"`
			State string `json:"state"`
		}
		if !smallJSON(w, r, &in) || in.Code == "" || in.State == "" || len(in.State) > 512 {
			return nil, teamidentity.ErrInvalid
		}
		user, err := signedIn(r.Context(), r)
		if err != nil {
			return nil, err
		}
		ctx := r.Context()
		if setup, err := s.SetupOf(ctx, opts.Auth.SetupCookie(r)); err == nil { // the way back of a test from the setup page
			ctx = setup.Context(ctx)
		}
		out, err := s.FinishCompanySignIn(ctx, team, in.Code, in.State, opts.Auth.ProviderCookie(r), user)
		opts.Auth.ClearOAuthStateCookie(w)
		if err != nil {
			return nil, err
		}
		if out.Session != nil {
			opts.Auth.SetSessionCookies(w, *out.Session)
		}
		return out, nil
	})
	mux.HandleFunc("POST /v1/auth/teams/{team_id}/sign-out", httpapi.ProviderSignOut(func(r *http.Request, token string) error {
		return s.CompanySignOut(r.Context(), r.PathValue("team_id"), token)
	}))
	// The test of the settings begins in the console, signed in, and comes back to the same address as every sign-in.
	mux.Handle("POST /v1/teams/{team_id}/identity/oidc/test", requireAuth(opts.Auth, requireCSRF(opts.Auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok {
			return
		}
		address, browser, err := s.StartTest(r.Context(), account, r.PathValue("team_id"))
		if err != nil {
			writeCompanySignInError(w, r, err)
			return
		}
		opts.Auth.SetOAuthStateCookie(w, browser)
		noStore(w)
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]string{"url": address}})
	}))))
}
