package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/passkeys"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

// Passkeys of the console (package signin) and of the admin panel (package operatorauth): the same routes twice, since each has
// its own passkeys, sessions and refusals.

const (
	passkeyRefusedMessage = "This passkey was not accepted. Use another way to sign in."
	passkeyLimitMessage   = "You have ten passkeys. Remove one first."
	passkeyKnownMessage   = "This passkey is on your account already."
)

// passkeyBody reads what the browser answered with, as PublicKeyCredential.toJSON gives it.
func passkeyBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	var in struct {
		Credential json.RawMessage `json:"credential"`
	}
	ok := operatorSecretBody(w, r, passkeys.MaxResponse, &in) && len(in.Credential) > 0
	return in.Credential, ok
}

func passkeyProofBody(w http.ResponseWriter, r *http.Request) (password, code string, ok bool) {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	ok = operatorSecretBody(w, r, 4096, &in) && len(in.Password) <= 1024 && len(in.Code) <= maxCode
	return in.Password, in.Code, ok
}

func passkeyNameBody(w http.ResponseWriter, r *http.Request) (name string, ok bool) {
	var in struct {
		Name string `json:"name"`
	}
	ok = operatorSecretBody(w, r, 1024, &in)
	return in.Name, ok
}

func registerOwnAccountPasskeys(open openRoute, mine mineRoute, opts Options) {
	s := opts.SignIn
	open("POST /v1/auth/passkeys/sign-in/start", func(w http.ResponseWriter, r *http.Request) error {
		out, err := s.StartPasskeySignIn(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	open("POST /v1/auth/passkeys/sign-in", func(w http.ResponseWriter, r *http.Request) error {
		response, ok := passkeyBody(w, r)
		if !ok {
			return signin.ErrInvalid
		}
		out, err := s.PasskeySignIn(r.Context(), response)
		if err != nil {
			return err
		}
		signInStep(w, r, opts, out)
		return nil
	})
	list := func(w http.ResponseWriter, r *http.Request, p principal) error {
		out, err := s.PasskeysOf(r.Context(), p.User.ID)
		if err != nil {
			return err
		}
		return data(w, out)
	}
	mine("GET /v1/auth/passkeys", list)
	mine("POST /v1/auth/passkeys/start", func(w http.ResponseWriter, r *http.Request, p principal) error {
		password, code, ok := passkeyProofBody(w, r)
		if !ok {
			return signin.ErrInvalid
		}
		out, err := s.StartPasskey(r.Context(), p.User.ID, signin.Proof{Password: password, Code: code, SignedInAt: p.Session.SignedInAt})
		if err != nil {
			return err
		}
		return data(w, out)
	})
	mine("POST /v1/auth/passkeys", func(w http.ResponseWriter, r *http.Request, p principal) error {
		response, ok := passkeyBody(w, r)
		if !ok {
			return signin.ErrInvalid
		}
		if err := s.AddPasskey(r.Context(), p.User.ID, response); err != nil {
			return err
		}
		return list(w, r, p)
	})
	mine("PATCH /v1/auth/passkeys/{credential_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		name, ok := passkeyNameBody(w, r)
		if !ok {
			return signin.ErrInvalid
		}
		if err := s.RenamePasskey(r.Context(), p.User.ID, r.PathValue("credential_id"), name); err != nil {
			return err
		}
		return list(w, r, p)
	})
	mine("DELETE /v1/auth/passkeys/{credential_id}", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.RemovePasskey(r.Context(), p.User.ID, r.PathValue("credential_id")); err != nil {
			return err
		}
		return list(w, r, p)
	})
	mine("POST /v1/auth/passkey-offer/answer", func(w http.ResponseWriter, r *http.Request, p principal) error {
		if err := s.AnswerPasskeyOffer(r.Context(), p.User.ID); err != nil {
			return err
		}
		return done(w)
	})
}

func registerOperatorPasskeys(mux *http.ServeMux, opts Options) {
	s := opts.OperatorAuth
	route := func(pattern string, run func(w http.ResponseWriter, r *http.Request, token, csrf string) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !operatorOriginAllowed(r, opts) {
				writeError(w, r, 403, "origin_failed", "This request didn’t come from the admin panel. Reload the panel and try again.")
				return
			}
			if err := run(w, r, operatorCookie(r), r.Header.Get("X-CSRF-Token")); err != nil {
				writeOperatorMFAError(w, r, err, opts.Features)
			}
		})
	}
	invalid := func(w http.ResponseWriter, r *http.Request) error {
		writeError(w, r, 400, "invalid_request", "Check what you entered.")
		return nil
	}
	route("POST /v1/operator/passkeys/sign-in/start", func(w http.ResponseWriter, r *http.Request, _, _ string) error {
		out, err := s.StartPasskeySignIn(r.Context())
		if err != nil {
			return err
		}
		return data(w, out)
	})
	route("POST /v1/operator/passkeys/sign-in", func(w http.ResponseWriter, r *http.Request, _, _ string) error {
		response, ok := passkeyBody(w, r)
		if !ok {
			return invalid(w, r)
		}
		session, err := s.PasskeySignIn(r.Context(), response)
		if err != nil {
			return err
		}
		operatorSignedIn(w, session)
		return nil
	})
	list := func(w http.ResponseWriter, r *http.Request, token, _ string) error {
		out, err := s.PasskeysOf(r.Context(), token)
		if err != nil {
			return err
		}
		return data(w, out)
	}
	route("GET /v1/operator/passkeys", list)
	route("POST /v1/operator/passkeys/start", func(w http.ResponseWriter, r *http.Request, token, csrf string) error {
		password, code, ok := passkeyProofBody(w, r)
		if !ok {
			return invalid(w, r)
		}
		out, err := s.StartPasskey(r.Context(), token, csrf, password, code)
		if err != nil {
			return err
		}
		return data(w, out)
	})
	route("POST /v1/operator/passkeys", func(w http.ResponseWriter, r *http.Request, token, csrf string) error {
		response, ok := passkeyBody(w, r)
		if !ok {
			return invalid(w, r)
		}
		if err := s.AddPasskey(r.Context(), token, csrf, response, auth.BrowserName(audit.ClientFrom(r.Context()).UserAgent)); err != nil {
			return err
		}
		return list(w, r, token, csrf)
	})
	route("PATCH /v1/operator/passkeys/{credential_id}", func(w http.ResponseWriter, r *http.Request, token, csrf string) error {
		name, ok := passkeyNameBody(w, r)
		if !ok {
			return invalid(w, r)
		}
		if err := s.RenamePasskey(r.Context(), token, csrf, r.PathValue("credential_id"), name); err != nil {
			return err
		}
		return list(w, r, token, csrf)
	})
	route("DELETE /v1/operator/passkeys/{credential_id}", func(w http.ResponseWriter, r *http.Request, token, csrf string) error {
		if err := s.RemovePasskey(r.Context(), token, csrf, r.PathValue("credential_id")); err != nil {
			return err
		}
		return list(w, r, token, csrf)
	})
	route("POST /v1/operator/passkey-offer/answer", func(w http.ResponseWriter, r *http.Request, token, csrf string) error {
		if err := s.AnswerPasskeyOffer(r.Context(), token, csrf); err != nil {
			return err
		}
		return done(w)
	})
}
