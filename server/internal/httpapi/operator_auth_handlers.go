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
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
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

// operatorOriginAllowed lets only the admin panel's own pages use its session: the console and the website share its domain, not
// its rights. Without an Origin it is no page of another site; where people have accounts here, a write needs one all the same.
func operatorOriginAllowed(r *http.Request, opts Options) bool {
	from := r.Header.Values("Origin")
	if len(from) == 0 {
		return opts.SignIn == nil || !unsafeMethod(r.Method)
	}
	return len(from) == 1 && from[0] != "" && from[0] == opts.Config.HTTP.AdminOrigin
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

// operatorSignedIn answers how far an operator's sign-in is, with the cookie that holds it.
func operatorSignedIn(w http.ResponseWriter, session operatorauth.Session) {
	setOperatorCookie(w, session)
	out := map[string]any{"email": session.Account.Email, "role": session.Account.Role, "csrf_token": session.CSRF, "mfa": session.MFA}
	if session.Passkeys != nil {
		out["passkeys"] = session.Passkeys
	}
	noStore(w)
	writeJSON(w, 200, SuccessResponse{Data: out})
}

func registerOperatorAuthentication(mux *http.ServeMux, opts Options) {
	service := opts.OperatorAuth
	if service == nil {
		return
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
			writeError(w, r, 409, "setup_complete", "The first admin is already set up. Sign in with that account.")
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			writeError(w, r, 400, "invalid_request", "This link does not work any more, or the password is shorter than 12 characters or too common.")
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator setup is unavailable.", err)
			return
		}
		operatorSignedIn(w, session)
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
		if writeOperatorRuleError(w, r, err, opts.Features) {
			return
		}
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) || expectedHTTPErrorOnly(err, operatorauth.ErrLocked) {
			writeError(w, r, 401, "invalid_credentials", signInRefusals[signin.ErrWrongCredentials].message)
			return
		}
		if err != nil {
			writeError(w, r, 503, "operator_unavailable", "Operator sign-in is unavailable.", err)
			return
		}
		operatorSignedIn(w, session)
	})
	mux.HandleFunc("GET /v1/operator/me", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		account, state, err := service.AuthenticatePending(r.Context(), operatorCookie(r), "", false)
		if writeOperatorRuleError(w, r, err, opts.Features) {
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
	registerOperatorPasskeys(mux, opts)
	mux.HandleFunc("POST /v1/operator/logout", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		_, _, err := service.AuthenticatePending(r.Context(), operatorCookie(r), r.Header.Get("X-CSRF-Token"), true)
		if expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) {
			// A session that already ended is signed out; one that has not needs its CSRF token.
			if _, _, err = service.AuthenticatePending(r.Context(), operatorCookie(r), "", false); err == nil || expectedHTTPErrorOnly(err, operatorauth.ErrAddress) {
				writeError(w, r, 403, "forbidden", "Operator session or CSRF token is invalid.")
				return
			}
		}
		// Signing out is allowed from every address.
		if err != nil && !expectedHTTPErrorOnly(err, operatorauth.ErrInvalid) && !expectedHTTPErrorOnly(err, operatorauth.ErrAddress) {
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
func writeOperatorRuleError(w http.ResponseWriter, r *http.Request, err error, features []string) bool {
	switch {
	case expectedHTTPErrorOnly(err, operatorauth.ErrAddress):
		message := "The admin panel does not answer to this address."
		if slices.Contains(features, serverfeature.Pbh) {
			message += " `pbh admin link` on the server opens it from anywhere."
		}
		writeError(w, r, 403, "address_not_allowed", message)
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
		if writeOperatorRuleError(w, r, err, opts.Features) {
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
