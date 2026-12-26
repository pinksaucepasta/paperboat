package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
)

const operatorSessionCookie = "pb-operator-session"

func operatorCookie(r *http.Request) string {
	cookie, err := r.Cookie(operatorSessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}
func setOperatorCookie(w http.ResponseWriter, session operatorauth.Session) {
	http.SetCookie(w, &http.Cookie{Name: operatorSessionCookie, Value: session.Token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, Expires: session.ExpiresAt})
}
func clearOperatorCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: operatorSessionCookie, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}
func operatorOriginAllowed(r *http.Request, opts Options) bool {
	if opts.SignIn != nil { // on a server with its own accounts the console shares the admin panel's domain, not its rights
		from := r.Header.Values("Origin")
		return len(from) == 0 && !unsafeMethod(r.Method) || len(from) == 1 && from[0] == opts.SignIn.AdminOrigin
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	} // non-browser API clients supply CSRF for authenticated writes
	for _, allowed := range opts.Config.HTTP.AllowedOrigins {
		if origin == allowed {
			return true
		}
	}
	return slices.Contains(opts.Config.HTTP.TrustedBrowserOrigins(), origin)
}
func operatorCredentialRequest(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	email, password, _, _, ok := operatorSetupRequest(w, r, false)
	return email, password, ok
}

// operatorSetupRequest also reads the setup token and the name, which only the setup route accepts.
func operatorSetupRequest(w http.ResponseWriter, r *http.Request, setup bool) (email, password, token, name string, ok bool) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Token    string `json:"token"`
		Name     string `json:"name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || strings.TrimSpace(body.Email) == "" || (!setup && (body.Token != "" || body.Name != "")) {
		writeError(w, r, 400, "invalid_request", "Valid email and password are required.")
		return "", "", "", "", false
	}
	return body.Email, body.Password, body.Token, body.Name, true
}
func registerOperatorAuthentication(mux *http.ServeMux, opts Options) {
	service := opts.OperatorAuth
	if service == nil {
		return
	}
	mux.HandleFunc("POST /v1/operator/email", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		email, _, ok := operatorCredentialRequest(w, r)
		if !ok {
			return
		}
		step, err := service.Discover(r.Context(), email)
		// An unknown email gets the same answer as an operator's, so this cannot enumerate
		// operator accounts (OWASP Authentication Cheat Sheet, "Authentication Responses");
		// sign-in then fails with the generic invalid_credentials.
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			step, err = "password", nil
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"next": step}})
	})
	finish := func(w http.ResponseWriter, r *http.Request, session operatorauth.Session) {
		setOperatorCookie(w, session)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"email": session.Account.Email, "role": session.Account.Role, "csrf_token": session.CSRF, "mfa": session.MFA}})
	}
	mux.HandleFunc("POST /v1/operator/setup", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		email, password, token, name, ok := operatorSetupRequest(w, r, true)
		if !ok {
			return
		}
		session, err := service.Setup(r.Context(), email, token, password, name)
		if expectedHTTPErrorOnly(err, operatorauth.ErrName) {
			writeError(w, r, 400, "operator_name", operatorNameMessage)
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrBootstrapConsumed) {
			writeError(w, r, 409, "setup_complete", "The first operator is already set up.")
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			writeError(w, r, 400, "invalid_request", "Operator setup was rejected. Check the setup token, the email and the password (12 or more characters).")
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator setup is unavailable.", err)
			return
		}
		finish(w, r, session)
	})
	mux.HandleFunc("POST /v1/operator/login", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		email, password, ok := operatorCredentialRequest(w, r)
		if !ok {
			return
		}
		session, err := service.Login(r.Context(), email, password)
		if writeOperatorRuleError(w, r, err) {
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) || expectedHTTPErrorOnly(err, operatorauth.ErrLocked) {
			writeError(w, r, 401, "invalid_credentials", "Operator sign-in failed.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator sign-in is unavailable.", err)
			return
		}
		finish(w, r, session)
	})
	mux.HandleFunc("GET /v1/operator/me", func(w http.ResponseWriter, r *http.Request) {
		account, state, err := service.AuthenticatePending(r.Context(), operatorCookie(r), "", false)
		if writeOperatorRuleError(w, r, err) {
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			writeError(w, r, 401, "unauthenticated", "Operator sign-in is required.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
			return
		}
		features, err := opts.features(r.Context())
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"email": account.Email, "name": account.Name, "role": account.Role, "mfa": state, "features": features}})
	})
	registerOperatorMFA(mux, opts)
	mux.HandleFunc("POST /v1/operator/logout", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		if _, _, err := service.AuthenticatePending(r.Context(), operatorCookie(r), r.Header.Get("X-CSRF-Token"), true); expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			writeError(w, r, 403, "forbidden", "Operator session or CSRF token is invalid.")
			return
		} else if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
			return
		}
		if err := service.Logout(r.Context(), operatorCookie(r)); err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator sign-out is unavailable.", err)
			return
		}
		clearOperatorCookie(w)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"status": "signed_out"}})
	})
}

// writeOperatorRuleError answers what the sign-in rules of a server with its own accounts refuse.
func writeOperatorRuleError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case expectedHTTPErrorOnly(err, operatorauth.ErrAddress):
		writeError(w, r, 403, "address_not_allowed", "The admin panel does not answer to this address. `pbh admin link` on the server opens it from anywhere.")
	case expectedHTTPErrorOnly(err, operatorauth.ErrPasswordOff):
		writeError(w, r, 403, "password_sign_in_off", "Signing in with a password is off. Use a sign-in provider.")
	default:
		return false
	}
	return true
}
func requireOperator(opts Options, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.OperatorAuth == nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.")
			return
		}
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		unsafe := unsafeMethod(r.Method)
		account, err := opts.OperatorAuth.Authenticate(r.Context(), operatorCookie(r), r.Header.Get("X-CSRF-Token"), unsafe)
		if writeOperatorRuleError(w, r, err) {
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			writeError(w, r, 403, "forbidden", "Operator sign-in is required.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
			return
		}
		p := principal{User: auth.User{ID: account.ID, PrimaryEmail: account.Email, Role: auth.Role(account.Role), Status: "active"}, Session: auth.Session{ID: account.ID, UserID: account.ID, OperatorAuthenticatedAt: account.AuthenticatedAt, ExpiresAt: time.Now().Add(time.Hour)}}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, p)))
	})
}
