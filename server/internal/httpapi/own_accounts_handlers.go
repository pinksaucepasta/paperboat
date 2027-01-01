package httpapi

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Signing in on a server with its own accounts (package signin). Routes without a session need the exact origin of the
// console or the admin panel, are limited per network (signInRoutes), and answer an unknown address like a wrong password.

const (
	addressNotAllowedMessage = "This server does not allow signing in from this network. Use an allowed network, or ask the server's admin."
	passwordCommonMessage    = "This password is among the first ones anybody tries. Choose another one."
	maxCode, maxPassword     = 64, 256
)

type signInRefusal struct {
	status  int
	message string
}

var signInRefusals = map[signin.Error]signInRefusal{
	signin.ErrWrongCredentials:    {401, "The address or the password is wrong. After five wrong tries nothing is accepted for 15 minutes."},
	signin.ErrPasswordOff:         {403, "Signing in with a password is off on this server. Use a sign-in provider."},
	signin.ErrMailOff:             {409, "This server sends no mail. Ask your admin for a reset link."},
	signin.ErrWrongCode:           {401, "That code was not accepted. Use the current one from your authenticator, or a recovery code."},
	signin.ErrExpired:             {401, "This sign-in took too long or was opened in another browser. Start again."},
	signin.ErrFactorOn:            {409, "Your second factor is on already."},
	signin.ErrFactorOff:           {409, "There is no authenticator to confirm. Start the setup again."},
	signin.ErrFactorRequired:      {409, "This server requires the second factor for your account."},
	signin.ErrProviderRefused:     {401, "The sign-in provider did not confirm who you are. Try again."},
	signin.ErrEmailTaken:          {409, "This address has an account already. Sign in with its password, then connect the provider under Account."},
	signin.ErrEmailUnconfirmed:    {403, "The provider does not say that your e-mail address is confirmed. Confirm it there, or ask this server's admin to trust the provider's addresses."},
	signin.ErrAccountExists:       {409, "This address has an account already."},
	signin.ErrProviderInUse:       {409, "This account at the provider belongs to somebody else here."},
	signin.ErrLastMethod:          {409, "This is your only way to sign in. Set a password or connect another provider first."},
	signin.ErrNotFound:            {404, "Not found."},
	signin.ErrName:                {400, "Enter a name of 1 to 80 characters."},
	signin.ErrInvalid:             {400, "Check what you entered."},
	signin.ErrForbidden:           {403, "This account may not do that."},
	signin.ErrPasskeyRefused:      {401, passkeyRefusedMessage},
	signin.ErrSignInAgain:         {401, "Sign in again first. That sign-in is good for 15 minutes."},
	signin.ErrPasskeyUnknown:      {401, passkeyRefusedMessage},
	signin.ErrPasskeyLimit:        {409, passkeyLimitMessage},
	signin.ErrPasskeyKnown:        {409, passkeyKnownMessage},
	signin.ErrNotWaiting:          {409, "This person does not wait for approval any more."},
	signin.ErrInvitationClosed:    {409, "This invitation is not open any more: it was accepted or revoked, or it has expired."},
	signin.ErrLocksYouOut:         {409, "This rule would lock you out. Add the address you are on first."},
	signin.ErrLastAdminSignIn:     {409, "No admin could sign in any more. Sign in as an admin through another provider first, or keep passwords on."},
	signin.ErrConnectFirst:        {403, "You could not sign in any more. Connect a sign-in provider to your own account first, under Account in the console."},
	signin.ErrEveryoneJoins:       {409, "Anyone on the internet could then become a member of this team. Set a list of addresses instead, or confirm."},
	signin.ErrTeamNotFound:        {404, "This team does not exist."},
	signin.ErrProviderUnreachable: {409, "The provider did not answer at this issuer address. Check the address and that this server can reach it."},
	signin.ErrProviderIDTaken:     {409, "This provider ID is already in use. Close and reopen the dialog to get a new one."},
}

// writeSignInError answers every refusal of package signin and what it calls.
func writeSignInError(w http.ResponseWriter, r *http.Request, err error) {
	noStore(w)
	write := func(status int, code, message string) {
		logHTTPRejection(r, status, code, err)
		writeError(w, r, status, code, message)
	}
	var known signin.Error
	switch {
	case errors.Is(err, credentials.ErrLocked):
		write(429, "sign_in_locked", "Too many wrong tries. Wait 15 minutes, then try again.")
	case errors.Is(err, credentials.ErrPasswordLength):
		write(400, "password_rules", "Use a password of 12 or more characters.")
	case errors.Is(err, credentials.ErrPasswordCommon):
		write(400, "password_common", passwordCommonMessage)
	case errors.Is(err, credentials.ErrNoKey):
		writeError(w, r, 503, "second_factor_unavailable", "The second factor needs the server's encryption key.", err)
	case errors.Is(err, signinrules.ErrAddress):
		write(403, "address_not_allowed", addressNotAllowedMessage)
	case errors.Is(err, signinrules.ErrEveryone):
		write(400, "range_is_everyone", "This is the same as Everyone. Choose Everyone.")
	case errors.Is(err, signinrules.ErrInvalid):
		write(400, "invalid_request", err.Error())
	case errors.Is(err, signinlinks.ErrInvalid):
		write(404, "link_invalid", "This link is not valid, or it was used. Ask for a new one.")
	case errors.Is(err, signinlinks.ErrExpired):
		write(409, "link_expired", "This link has expired. Ask for a new one.")
	case errors.Is(err, auth.ErrRegistrationsOff):
		write(403, "registrations_off", "Only invited people can make an account on this server.")
	case errors.Is(err, auth.ErrNotOnList):
		write(403, "not_on_registration_list", "This address may not make an account on this server. Ask its admin for an invitation.")
	case errors.Is(err, auth.ErrRegistrationsFull):
		write(403, "registrations_full", "This server takes no new accounts for now. Try again later, or ask its admin for an invitation.")
	case errors.Is(err, auth.ErrWaiting):
		write(403, "approval_pending", "An admin of this server has to let you in.")
	case errors.Is(err, auth.ErrAccountExists):
		write(409, "account_exists", "This address has an account already. Sign in, or ask your admin for a reset link.")
	case errors.Is(err, auth.ErrUnauthenticated):
		write(401, "unauthenticated", "Authentication is required.")
	case errors.Is(err, auth.ErrCSRF):
		write(403, "csrf_failed", "This page is out of date. Reload it and try again.")
	case errors.Is(err, auth.ErrAccountBanned), errors.Is(err, auth.ErrIPBlocked), errors.Is(err, emailpolicy.ErrInvalid):
		writeSignInFailure(w, r, err)
	case errors.As(err, &known):
		answer := signInRefusals[known]
		write(answer.status, string(known), answer.message)
	default:
		if teamInvitationRefused(w, r, err) {
			return
		}
		writeError(w, r, 503, "sign_in_unavailable", "Signing in is not available right now. Try again.", err)
	}
}

// teamInvitationRefused answers what a team refuses when an invitation is made or accepted.
func teamInvitationRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	var full *teams.LimitError
	switch {
	case errors.As(err, &full):
		writeError(w, r, 409, "team_limit", "The team is full. Ask its admin to remove somebody first.")
	case errors.Is(err, teams.ErrConflict):
		writeError(w, r, 409, "conflict", "This person is in the team already, or the name is taken.")
	case errors.Is(err, teams.ErrSuspended):
		writeError(w, r, 409, "team_suspended", teamSuspendedMessage)
	case errors.Is(err, teams.ErrExpired), errors.Is(err, teams.ErrNotFound), errors.Is(err, teams.ErrForbidden):
		writeError(w, r, 404, "link_invalid", "This invitation is not valid any more. Ask for a new one.")
	case errors.Is(err, teams.ErrInvalid), errors.Is(err, teams.ErrReservedSlug):
		writeError(w, r, 400, "invalid_request", "Check what you entered.")
	default:
		return false
	}
	return true
}

// userCodeHeader names the request of pb or the phone app that the sign-in page was opened for.
const userCodeHeader = "Paperboat-User-Code"

// signInStep answers how far a sign-in is, with the cookies that hold it.
func signInStep(w http.ResponseWriter, r *http.Request, opts Options, out signin.Outcome) {
	if code := r.Header.Get(userCodeHeader); out.Waiting != "" && code != "" && len(code) <= 32 {
		// The person has their answer either way; without this pb only waits until its code runs out.
		if err := opts.DeviceAuth.RefuseWaiting(r.Context(), code, out.Waiting); err != nil {
			logHTTPRejection(r, http.StatusInternalServerError, "internal_error", err)
		}
	}
	noStore(w)
	data := map[string]any{"state": out.State}
	if out.JoinedTeam != nil {
		data["joined_team"] = out.JoinedTeam
	}
	if out.Passkeys != nil {
		data["passkeys"] = out.Passkeys
	}
	if out.Session != nil {
		opts.Auth.SetSessionCookies(w, *out.Session)
	}
	if out.Operator != nil {
		setOperatorCookie(w, *out.Operator)
		data["csrf_token"] = out.Operator.CSRF
	}
	writeJSON(w, http.StatusOK, SuccessResponse{Data: data})
}

func registerOwnAccounts(mux *http.ServeMux, opts Options) {
	s := opts.SignIn
	origins := opts.Config.HTTP.TrustedBrowserOrigins()
	if s.AdminOrigin != "" {
		origins = append(slices.Clone(origins), s.AdminOrigin)
	}
	// open is a route for somebody who is not signed in: a write from one of our two pages.
	open := func(pattern string, run func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if from := r.Header.Values("Origin"); unsafeMethod(r.Method) && (len(from) != 1 || !slices.Contains(origins, from[0])) {
				writeError(w, r, http.StatusForbidden, "origin_failed", "This request didn’t come from Paperboat. Open the console and try again.")
				return
			}
			if err := run(w, r); err != nil {
				writeSignInError(w, r, err)
			}
		})
	}
	// mine is a route for the signed-in person, in a browser.
	mine := func(pattern string, run func(w http.ResponseWriter, r *http.Request, p principal) error) {
		mux.Handle(pattern, requireBrowserSession(opts.Auth, requireCSRF(opts.Auth, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			if err := run(w, r, p); err != nil {
				writeSignInError(w, r, err)
			}
		}))))
	}
	registerOwnAccountSignIn(open, opts)
	registerOwnAccountFactor(open, mine, opts)
	registerOwnAccountPasskeys(open, mine, opts)
	registerOwnAccountProviders(open, opts)
	mux.HandleFunc("POST /v1/auth/providers/{provider_id}/sign-out", ProviderSignOut(func(r *http.Request, token string) error {
		return s.ProviderSignOut(r.Context(), r.PathValue("provider_id"), token)
	}))
	registerOwnAccountSettings(mine, opts)
	registerOwnAccountAdmin(mux, opts)
	if opts.GitHub != nil {
		registerPanelGitHub(mux, opts)
	}
	mux.Handle("POST /v1/teams", requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, createOwnTeam(opts)))))
}

// ProviderSignOut is the address where a sign-in provider says that somebody's session there ended (OpenID Connect Back-Channel
// Logout 1.0). The token is the only proof, and every bad one gets the same answer.
func ProviderSignOut(end func(r *http.Request, token string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		switch err := end(r, r.PostFormValue("logout_token")); {
		case errors.Is(err, oidclogin.ErrLogoutToken):
			logHTTPRejection(r, 400, "logout_token_invalid", err)
			writeError(w, r, 400, "logout_token_invalid", "The logout token is not valid.")
		case errors.Is(err, oidclogin.ErrUnreachable):
			writeError(w, r, 503, "provider_unreachable", "The provider did not answer when its keys were asked for. Send it again.", err)
		case err != nil:
			writeError(w, r, 503, "sign_in_unavailable", "Signing out is not available right now. Try again.", err)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}
}

type (
	openRoute func(pattern string, run func(http.ResponseWriter, *http.Request) error)
	mineRoute func(pattern string, run func(http.ResponseWriter, *http.Request, principal) error)
)

func data(w http.ResponseWriter, value any) error {
	noStore(w)
	writeJSON(w, http.StatusOK, SuccessResponse{Data: value})
	return nil
}

func done(w http.ResponseWriter) error {
	noStore(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func registerOwnAccountSignIn(open openRoute, opts Options) {
	s := opts.SignIn
	open("GET /v1/auth/options", func(w http.ResponseWriter, r *http.Request) error {
		out, err := s.Options(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	open("POST /v1/auth/password/sign-in", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if !operatorSecretBody(w, r, 4096, &in) || in.Email == "" || len(in.Email) > 320 || in.Password == "" {
			return signin.ErrInvalid
		}
		out, err := s.PasswordSignIn(r.Context(), in.Email, in.Password)
		if err != nil {
			return err
		}
		signInStep(w, r, opts, out)
		return nil
	})
	open("POST /v1/auth/password/sign-up", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Email    string `json:"email"`
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if !operatorSecretBody(w, r, 4096, &in) || len(in.Password) > maxPassword*4 {
			return signin.ErrInvalid
		}
		out, browser, err := s.SignUp(r.Context(), in.Email, in.Name, in.Password)
		if err != nil {
			return err
		}
		if browser != "" {
			opts.Auth.SetSignUpCookie(w, browser)
		}
		signInStep(w, r, opts, out)
		return nil
	})
	open("POST /v1/auth/password/forgot", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Email string `json:"email"`
		}
		if !operatorSecretBody(w, r, 1024, &in) || in.Email == "" || len(in.Email) > 320 {
			return signin.ErrInvalid
		}
		if err := s.Forgot(r.Context(), in.Email); err != nil {
			return err
		}
		return done(w)
	})
	open("POST /v1/auth/links/inspect", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Token string `json:"token"`
		}
		if !operatorSecretBody(w, r, 1024, &in) || in.Token == "" {
			return signin.ErrInvalid
		}
		out, err := s.InspectLink(r.Context(), in.Token, opts.Auth.ProviderCookie(r))
		if err != nil {
			return err
		}
		return data(w, out)
	})
	open("POST /v1/auth/links/use", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Token    string `json:"token"`
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		if !operatorSecretBody(w, r, 4096, &in) || in.Token == "" {
			return signin.ErrInvalid
		}
		out, err := s.UseLink(r.Context(), signin.LinkUse{Token: in.Token, Name: in.Name, Password: in.Password, Browser: opts.Auth.ProviderCookie(r), AdminPanel: r.Header.Get("Origin") == s.AdminOrigin})
		if err != nil {
			return err
		}
		opts.Auth.ClearOAuthStateCookie(w)
		signInStep(w, r, opts, out)
		return nil
	})
}

// codeBody reads the code of an authenticator or a recovery code.
func codeBody(w http.ResponseWriter, r *http.Request) (string, error) {
	var in struct {
		Code string `json:"code"`
	}
	if !operatorSecretBody(w, r, 1024, &in) || in.Code == "" || len(in.Code) > maxCode {
		return "", signin.ErrInvalid
	}
	return in.Code, nil
}

func registerOwnAccountFactor(open openRoute, mine mineRoute, opts Options) {
	s := opts.SignIn
	open("POST /v1/auth/second-factor/verify", func(w http.ResponseWriter, r *http.Request) error {
		code, err := codeBody(w, r)
		if err != nil {
			return err
		}
		out, err := s.VerifyFactor(r.Context(), opts.Auth.SessionCookie(r), r.Header.Get(auth.CSRFHeaderName), code)
		if err != nil {
			return err
		}
		signInStep(w, r, opts, out)
		return nil
	})
	// person is who sets the factor up: signed in, or on the way and required to. Either way with the CSRF token.
	person := func(r *http.Request) (signin.Person, time.Time, error) {
		user, session, err := opts.Auth.AuthenticateRequest(r.Context(), r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			return signin.Person{Cookie: opts.Auth.SessionCookie(r), CSRF: r.Header.Get(auth.CSRFHeaderName)}, time.Time{}, nil
		}
		if err == nil {
			err = opts.Auth.ValidateCSRF(r.Context(), r)
		}
		return signin.Person{UserID: user.ID, SessionID: session.ID}, session.SignedInAt, err
	}
	open("POST /v1/auth/second-factor/setup", func(w http.ResponseWriter, r *http.Request) error {
		password, _, ok := passkeyProofBody(w, r)
		if !ok {
			return signin.ErrInvalid
		}
		who, at, err := person(r)
		if err != nil {
			return err
		}
		out, err := s.SetupFactor(r.Context(), who, signin.Proof{Password: password, SignedInAt: at})
		if err != nil {
			return err
		}
		return data(w, out)
	})
	open("POST /v1/auth/second-factor/setup/confirm", func(w http.ResponseWriter, r *http.Request) error {
		code, err := codeBody(w, r)
		if err != nil {
			return err
		}
		who, _, err := person(r)
		if err != nil {
			return err
		}
		codes, out, err := s.ConfirmFactor(r.Context(), who, code)
		if err != nil {
			return err
		}
		if out.Session != nil {
			opts.Auth.SetSessionCookies(w, *out.Session)
		}
		answer := map[string]any{"recovery_codes": codes}
		if out.Passkeys != nil {
			answer["passkeys"] = out.Passkeys
		}
		return data(w, answer)
	})
	mine("POST /v1/auth/second-factor/recovery-codes", func(w http.ResponseWriter, r *http.Request, p principal) error {
		code, err := codeBody(w, r)
		if err != nil {
			return err
		}
		codes, err := s.NewRecoveryCodes(r.Context(), p.User.ID, code)
		if err != nil {
			return err
		}
		return data(w, map[string]any{"recovery_codes": codes})
	})
	mine("POST /v1/auth/second-factor/turn-off", func(w http.ResponseWriter, r *http.Request, p principal) error {
		code, err := codeBody(w, r)
		if err != nil {
			return err
		}
		if err = s.TurnOffFactor(r.Context(), p.User.ID, p.Session.ID, code); err != nil {
			return err
		}
		return done(w)
	})
}

func registerOwnAccountProviders(open openRoute, opts Options) {
	s := opts.SignIn
	// signedIn is who connects a provider; "" when nobody is signed in on this browser.
	signedIn := func(r *http.Request) (string, time.Time, error) {
		user, session, err := opts.Auth.AuthenticateRequest(r.Context(), r)
		if errors.Is(err, auth.ErrUnauthenticated) {
			return "", time.Time{}, nil
		}
		return user.ID, session.SignedInAt, err
	}
	open("POST /v1/auth/providers/{provider_id}/start", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Purpose  string `json:"purpose"`
			Password string `json:"password"`
			Code     string `json:"code"`
		}
		if !operatorSecretBody(w, r, 4096, &in) || len(in.Password) > 1024 || len(in.Code) > maxCode {
			return signin.ErrInvalid
		}
		if in.Purpose == signin.PurposeAdminPanel && r.Header.Get("Origin") != s.AdminOrigin {
			return signin.ErrForbidden
		}
		var address, browser string
		var err error
		if in.Purpose == signin.PurposeConnect {
			userID, at, err := signedIn(r)
			if err != nil {
				return err
			}
			if userID == "" {
				return auth.ErrUnauthenticated
			}
			if err = opts.Auth.ValidateCSRF(r.Context(), r); err != nil {
				return err
			}
			address, browser, err = s.ConnectProvider(r.Context(), r.PathValue("provider_id"), userID, signin.Proof{Password: in.Password, Code: in.Code, SignedInAt: at})
			if err != nil {
				return err
			}
		} else if address, browser, err = s.StartProvider(r.Context(), r.PathValue("provider_id"), in.Purpose); err != nil {
			return err
		}
		opts.Auth.SetOAuthStateCookie(w, browser)
		return data(w, map[string]string{"url": address})
	})
	open("POST /v1/auth/providers/{provider_id}/callback", func(w http.ResponseWriter, r *http.Request) error {
		var in struct {
			Code  string `json:"code"`
			State string `json:"state"`
		}
		if !operatorSecretBody(w, r, 8192, &in) || in.Code == "" || in.State == "" || len(in.State) > 512 {
			return signin.ErrInvalid
		}
		userID, _, err := signedIn(r)
		if err != nil {
			return err
		}
		out, err := s.FinishProvider(r.Context(), r.PathValue("provider_id"), in.Code, in.State, opts.Auth.ProviderCookie(r), userID)
		opts.Auth.ClearOAuthStateCookie(w)
		if err != nil {
			return err
		}
		if out.Operator != nil && r.Header.Get("Origin") != s.AdminOrigin {
			return signin.ErrForbidden
		}
		signInStep(w, r, opts, out)
		return nil
	})
}

func registerOwnAccountSettings(mine mineRoute, opts Options) {
	s := opts.SignIn
	mine("PUT /v1/auth/password", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in struct {
			Current  string `json:"current_password"`
			Code     string `json:"code"`
			Password string `json:"password"`
		}
		if !operatorSecretBody(w, r, 4096, &in) || len(in.Code) > maxCode {
			return signin.ErrInvalid
		}
		if err := s.ChangePassword(r.Context(), p.User.ID, p.Session.ID, signin.Proof{Password: in.Current, Code: in.Code, SignedInAt: p.Session.SignedInAt}, in.Password); err != nil {
			return err
		}
		return done(w)
	})
	mine("GET /v1/auth/methods", func(w http.ResponseWriter, r *http.Request, p principal) error {
		out, err := s.Methods(r.Context(), p.User.ID)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	mine("DELETE /v1/auth/methods/{provider_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.Disconnect(r.Context(), p.User.ID, r.PathValue("provider_id")); err != nil {
			return err
		}
		return done(w)
	})
	mine("GET /v1/auth/sessions", func(w http.ResponseWriter, r *http.Request, p principal) error {
		limit, offset, ok := readOffsetPage(w, r)
		if !ok {
			return nil
		}
		out, total, err := opts.Auth.SignIns(r.Context(), p.User.ID, p.Session.ID, limit, offset)
		if err != nil {
			return err
		}
		return data(w, paging.ByOffset(out, limit, offset, total))
	})
	mine("DELETE /v1/auth/sessions/{session_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		group := r.URL.Query().Get("group")
		if group != "" && group != "1" {
			return signin.ErrInvalid
		}
		if group == "1" {
			if err := s.EndSignInGroup(r.Context(), p.User.ID, p.Session.ID, r.PathValue("session_id")); err != nil {
				return err
			}
			return done(w)
		}
		if err := s.EndSignIn(r.Context(), p.User.ID, r.PathValue("session_id")); err != nil {
			return err
		}
		return done(w)
	})
	mine("POST /v1/auth/sessions/revoke-others", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.EndOtherSignIns(r.Context(), p.User.ID, p.Session.ID); err != nil {
			return err
		}
		return done(w)
	})
}

// everybodyWaiting approves or declines some of everybody who waits and says how many are left (signin.Left).
func everybodyWaiting(w http.ResponseWriter, r *http.Request, p principal, act func(context.Context, string, *time.Time) (signin.Left, error)) error {
	var in struct {
		Before *time.Time `json:"before"`
	}
	if !operatorSecretBody(w, r, 1024, &in) {
		return signin.ErrInvalid
	}
	out, err := act(r.Context(), p.User.ID, in.Before)
	if err != nil {
		return err
	}
	return data(w, out)
}

func registerOwnAccountAdmin(mux *http.ServeMux, opts Options) {
	s := opts.SignIn
	admin := func(pattern string, run func(w http.ResponseWriter, r *http.Request, p principal) error) {
		mux.Handle(pattern, operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := principalFromContext(r.Context())
			if err := run(w, r, p); err != nil {
				writeSignInError(w, r, err)
			}
		})))
	}
	admin("GET /v1/admin/settings/sign-in", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := s.Settings(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("PUT /v1/admin/settings/sign-in", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in struct {
			Rules     signinrules.Rules `json:"rules"`
			Confirmed bool              `json:"everyone_joins_confirmed"`
		}
		if !operatorSecretBody(w, r, 256<<10, &in) {
			return signin.ErrInvalid
		}
		out, err := s.SaveRules(r.Context(), p.User.ID, in.Rules, in.Confirmed)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("GET /v1/admin/settings/sign-in/providers", func(w http.ResponseWriter, r *http.Request, _ principal) error {
		out, err := s.Providers(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("POST /v1/admin/settings/sign-in/providers", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in signin.ProviderInput
		if !operatorSecretBody(w, r, 8192, &in) {
			return signin.ErrInvalid
		}
		out, err := s.AddProvider(r.Context(), p.User.ID, in)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: out})
		return nil
	})
	admin("PUT /v1/admin/settings/sign-in/providers/{provider_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in signin.ProviderInput
		if !operatorSecretBody(w, r, 8192, &in) {
			return signin.ErrInvalid
		}
		out, err := s.UpdateProvider(r.Context(), p.User.ID, r.PathValue("provider_id"), in)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("DELETE /v1/admin/settings/sign-in/providers/{provider_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.RemoveProvider(r.Context(), p.User.ID, r.PathValue("provider_id")); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/users/invitations", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in struct {
			Email  string `json:"email"`
			TeamID string `json:"team_id"`
			Role   string `json:"role"`
		}
		if !operatorSecretBody(w, r, 2048, &in) {
			return signin.ErrInvalid
		}
		out, err := s.Invite(r.Context(), p.User.ID, in.Email, in.TeamID, in.Role)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: out})
		return nil
	})
	if opts.Operator != nil {
		mux.Handle("GET /v1/admin/users/invitations", operatorRoute(opts, operatorRead(opts.Operator, "invitations", "")))
	}
	admin("DELETE /v1/admin/users/invitations/{invitation_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.RevokeInvitation(r.Context(), p.User.ID, r.PathValue("invitation_id")); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/users/{user_id}/reset-link", func(w http.ResponseWriter, r *http.Request, p principal) error {
		out, err := s.ResetLink(r.Context(), p.User.ID, string(p.User.Role), r.PathValue("user_id"))
		if err != nil {
			return err
		}
		return data(w, out)
	})
	admin("POST /v1/admin/users/{user_id}/confirm-email", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.ConfirmAddress(r.Context(), p.User.ID, r.PathValue("user_id")); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/users/{user_id}/approve", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.Approve(r.Context(), p.User.ID, r.PathValue("user_id")); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/users/{user_id}/decline", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.Decline(r.Context(), p.User.ID, r.PathValue("user_id")); err != nil {
			return err
		}
		return done(w)
	})
	admin("POST /v1/admin/users/approve-waiting", func(w http.ResponseWriter, r *http.Request, p principal) error {
		return everybodyWaiting(w, r, p, s.ApproveWaiting)
	})
	admin("POST /v1/admin/users/decline-waiting", func(w http.ResponseWriter, r *http.Request, p principal) error {
		return everybodyWaiting(w, r, p, s.DeclineWaiting)
	})
	admin("POST /v1/admin/teams", func(w http.ResponseWriter, r *http.Request, p principal) error {
		var in struct {
			Name  string `json:"name"`
			Owner string `json:"owner_user_id"`
		}
		if !operatorSecretBody(w, r, 2048, &in) {
			return signin.ErrInvalid
		}
		id, err := s.CreateTeam(r.Context(), p.User.ID, in.Owner, in.Name, r.Header.Get("Idempotency-Key"))
		if errors.Is(err, teams.ErrConflict) {
			writeError(w, r, http.StatusConflict, "team_name_taken", "A team with this name exists already. Choose another name.")
			return nil
		}
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: map[string]string{"team_id": id}})
		return nil
	})
}

// createOwnTeam makes a team without seats to buy, for whom the rules let make one.
func createOwnTeam(opts Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		var in teams.CreateRequest
		if !operatorSecretBody(w, r, 4096, &in) || in.OperationID == "" || in.OperationID != r.Header.Get("Idempotency-Key") {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "Name the team and send the operation ID as the Idempotency-Key too.")
			return
		}
		may, err := opts.SignIn.MayCreateTeam(r.Context(), p.User.ID)
		if err != nil {
			writeSignInError(w, r, err)
			return
		}
		if !may {
			writeError(w, r, http.StatusForbidden, "team_creation_admins_only", "Only an admin of this server can make a team. Ask them to make one for you.")
			return
		}
		team, err := opts.Teams.Create(r.Context(), p.User.ID, in)
		if errors.Is(err, teams.ErrConflict) {
			writeError(w, r, http.StatusConflict, "team_reserved", "This team identifier is taken. Choose another one.")
			return
		}
		if err != nil {
			writeSignInError(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, SuccessResponse{Data: map[string]string{"team_id": team.TeamID}})
	})
}
