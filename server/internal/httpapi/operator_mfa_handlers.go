package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

// registerOperatorMFA serves the second-factor routes. Each needs the session cookie and its CSRF token, and an
// allowed origin; none needs a complete session, since they are how a pending one becomes complete.
func registerOperatorMFA(mux *http.ServeMux, opts Options) {
	service := opts.OperatorAuth
	// step runs one MFA call with the common origin, session and error handling.
	step := func(pattern string, withCode bool, run func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !operatorOriginAllowed(r, opts) {
				writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
				return
			}
			code := ""
			if withCode {
				var body struct {
					Code string `json:"code"`
				}
				if !operatorSecretBody(w, r, 1024, &body) || body.Code == "" || len(body.Code) > 64 {
					writeError(w, r, 400, "invalid_request", "A code is required.")
					return
				}
				code = body.Code
			}
			out, full, err := run(r, operatorCookie(r), r.Header.Get("X-CSRF-Token"), code)
			if err != nil {
				writeOperatorMFAError(w, r, err, opts.Features)
				return
			}
			if full.Token != "" { // the pending session became this one
				setOperatorCookie(w, full)
				out["mfa"], out["csrf_token"] = full.MFA, full.CSRF
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, 200, SuccessResponse{Data: out})
		})
	}
	step("POST /v1/operator/mfa/enroll", false, func(r *http.Request, token, csrf, _ string) (map[string]any, operatorauth.Session, error) {
		out, err := service.EnrollStart(r.Context(), token, csrf)
		return map[string]any{"secret": out.Secret, "otpauth_uri": out.URI}, operatorauth.Session{}, err
	})
	step("POST /v1/operator/mfa/enroll/confirm", true, func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error) {
		codes, full, err := service.EnrollConfirm(r.Context(), token, csrf, code)
		return map[string]any{"recovery_codes": codes}, full, err
	})
	step("POST /v1/operator/mfa/verify", true, func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error) {
		full, err := service.Verify(r.Context(), token, csrf, code)
		out := map[string]any{}
		if full.Passkeys != nil {
			out["passkeys"] = full.Passkeys
		}
		return out, full, err
	})
	step("POST /v1/operator/mfa/recovery-codes", true, func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error) {
		codes, err := service.RegenerateRecoveryCodes(r.Context(), token, csrf, code)
		return map[string]any{"recovery_codes": codes}, operatorauth.Session{}, err
	})
	step("POST /v1/operator/mfa/replace", true, func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error) {
		out, err := service.ReplaceStart(r.Context(), token, csrf, code)
		return map[string]any{"secret": out.Secret, "otpauth_uri": out.URI}, operatorauth.Session{}, err
	})
	step("POST /v1/operator/mfa/replace/confirm", true, func(r *http.Request, token, csrf, code string) (map[string]any, operatorauth.Session, error) {
		codes, err := service.ReplaceConfirm(r.Context(), token, csrf, code)
		return map[string]any{"recovery_codes": codes}, operatorauth.Session{}, err
	})
	mux.HandleFunc("POST /v1/operator/name", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if !operatorSecretBody(w, r, 1024, &body) {
			writeError(w, r, 400, "operator_name", operatorNameMessage)
			return
		}
		if err := service.Rename(r.Context(), operatorCookie(r), r.Header.Get("X-CSRF-Token"), body.Name); err != nil {
			writeOperatorMFAError(w, r, err, opts.Features)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/operator/password", func(w http.ResponseWriter, r *http.Request) {
		if !operatorOriginAllowed(r, opts) {
			writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
			return
		}
		var body struct {
			Password    string `json:"password"`
			NewPassword string `json:"new_password"`
			Code        string `json:"code"`
		}
		if !operatorSecretBody(w, r, 4096, &body) || body.Password == "" || len(body.Password) > 1024 || body.Code == "" || len(body.Code) > 64 {
			writeError(w, r, 400, "invalid_request", "Your present password, a new one and a code are required.")
			return
		}
		if err := service.ChangePassword(r.Context(), operatorCookie(r), r.Header.Get("X-CSRF-Token"), body.Password, body.NewPassword, body.Code); err != nil {
			writeOperatorMFAError(w, r, err, opts.Features)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// operatorSecretBody decodes a small JSON body of a sign-in route; the caller answers when it does not fit.
func operatorSecretBody(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(into) == nil
}

const operatorNameMessage = "Enter a name of 1 to 80 characters."
const operatorLockedMessage = "Too many wrong codes or passwords. Wait 15 minutes, then try again."

func writeOperatorMFAError(w http.ResponseWriter, r *http.Request, err error, features []string) {
	if writeOperatorRuleError(w, r, err, features) {
		return
	}
	switch {
	case expectedHTTPErrorOnly(err, operatorauth.ErrPasswordCommon):
		writeError(w, r, 400, "password_common", passwordCommonMessage)
	case expectedHTTPErrorOnly(err, operatorauth.ErrInvalid):
		writeError(w, r, 403, "forbidden", "Operator session or CSRF token is invalid.")
	case expectedHTTPErrorOnly(err, operatorauth.ErrMFAInvalid):
		writeError(w, r, 401, "invalid_code", "That was not accepted. Use the current code from your authenticator.")
	case expectedHTTPErrorOnly(err, operatorauth.ErrName):
		writeError(w, r, 400, "operator_name", operatorNameMessage)
	case expectedHTTPErrorOnly(err, operatorauth.ErrLocked):
		writeError(w, r, 429, "operator_locked", operatorLockedMessage)
	case expectedHTTPErrorOnly(err, operatorauth.ErrPassword):
		writeError(w, r, 400, "password_rules", "Use a new password of 12 or more characters.")
	case expectedHTTPErrorOnly(err, operatorauth.ErrMFAState):
		writeError(w, r, 409, "mfa_state", "That step does not apply to this session.")
	case expectedHTTPErrorOnly(err, operatorauth.ErrMFAUnavailable):
		writeError(w, r, 503, "mfa_unavailable", "Operator second factor is not available on this server.", err)
	case errors.Is(err, passkeys.ErrUnknown):
		logHTTPRejection(r, 401, "passkey_unknown", err)
		writeError(w, r, 401, "passkey_unknown", passkeyRefusedMessage)
	case errors.Is(err, passkeys.ErrLast):
		writeError(w, r, 409, string(signin.ErrLastMethod), signInRefusals[signin.ErrLastMethod].message)
	case errors.Is(err, passkeys.ErrRefused):
		logHTTPRejection(r, 401, "passkey_refused", err)
		writeError(w, r, 401, "passkey_refused", passkeyRefusedMessage)
	case errors.Is(err, passkeys.ErrExpired):
		writeError(w, r, 401, "sign_in_expired", signInRefusals[signin.ErrExpired].message)
	case errors.Is(err, passkeys.ErrLimit):
		writeError(w, r, 409, "passkey_limit", passkeyLimitMessage)
	case errors.Is(err, passkeys.ErrKnown):
		writeError(w, r, 409, "passkey_known", passkeyKnownMessage)
	case errors.Is(err, passkeys.ErrName):
		writeError(w, r, 400, "invalid_request", "Enter a name of 1 to 64 characters.")
	case errors.Is(err, passkeys.ErrNotFound), errors.Is(err, passkeys.ErrOff):
		writeError(w, r, 404, "not_found", "Not found.")
	default:
		writeError(w, r, 503, "operator_unavailable", "Operator authentication is unavailable.", err)
	}
}
