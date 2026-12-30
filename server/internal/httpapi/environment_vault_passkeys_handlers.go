package httpapi

import (
	"context"
	"net/http"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
)

// environmentVaultPasskeyKeys is what pb needs to wrap a new password for every passkey: their signed public keys. Never a
// wrapped key: that is the browser session's.
func environmentVaultPasskeyKeys(service *environment.Service) http.HandlerFunc {
	type key struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Salt      []byte `json:"salt"`
		PublicKey []byte `json:"public_key"`
		Signature []byte `json:"signature"`
	}
	return func(w http.ResponseWriter, r *http.Request) {
		account, ok := vaultScopePrincipal(w, r)
		if !ok || !requirePersonalWorkspaceTarget(w, r) {
			return
		}
		out, err := service.VaultPasskeys(r.Context(), account)
		if err != nil {
			writeEnvironmentError(w, r, err)
			return
		}
		keys := make([]key, 0, len(out.Passkeys))
		for _, p := range out.Passkeys {
			keys = append(keys, key{ID: p.ID, Name: p.Name, Salt: p.Salt, PublicKey: p.PublicKey, Signature: p.Signature})
		}
		writeJSON(w, http.StatusOK, SuccessResponse{Data: map[string]any{"passkeys": keys}})
	}
}

// registerEnvironmentVaultPasskeyRoutes: the passkeys that open the vault are the person's own browser session's alone; a
// token, pb and a recipe unlock with the password and get no wrapped key.
func registerEnvironmentVaultPasskeyRoutes(mux *http.ServeMux, service *environment.Service, sessions *auth.Service) {
	read := func(next http.Handler) http.Handler { return requireBrowserSession(sessions, mcpBrowserOnly(next)) }
	write := func(next http.Handler) http.Handler { return read(requireCSRF(sessions, next)) }
	// change answers with the passkeys as they are afterwards.
	change := func(work func(ctx context.Context, account string, r *http.Request, decode func(any) bool) error) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			account, ok := vaultScopePrincipal(w, r)
			if !ok || !requirePersonalWorkspaceTarget(w, r) {
				return
			}
			limitEnvironmentJSON(w, r, 16<<10)
			refused := false
			err := work(r.Context(), account, r, func(body any) bool {
				refused = !decodeStrictJSON(w, r, body)
				return !refused
			})
			if refused {
				return
			}
			var out environment.VaultPasskeys
			if err == nil {
				out, err = service.VaultPasskeys(r.Context(), account)
			}
			if err != nil {
				writeEnvironmentError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, SuccessResponse{Data: out})
		})
	}
	mux.Handle("GET /v1/environment-vault/passkeys", read(change(func(context.Context, string, *http.Request, func(any) bool) error { return nil })))
	mux.Handle("POST /v1/environment-vault/passkeys", write(change(func(ctx context.Context, account string, _ *http.Request, decode func(any) bool) error {
		var body environment.VaultPasskeyAdd
		if !decode(&body) {
			return nil
		}
		return service.AddVaultPasskey(ctx, account, body)
	})))
	mux.Handle("POST /v1/environment-vault/passkey-offer/answer", write(change(func(ctx context.Context, account string, _ *http.Request, _ func(any) bool) error {
		return service.AnswerVaultPasskeyOffer(ctx, account)
	})))
	mux.Handle("PATCH /v1/environment-vault/passkeys/{credential_id}", write(change(func(ctx context.Context, account string, r *http.Request, decode func(any) bool) error {
		var body struct {
			Name string `json:"name"`
		}
		if !decode(&body) {
			return nil
		}
		return service.RenameVaultPasskey(ctx, account, r.PathValue("credential_id"), body.Name)
	})))
	mux.Handle("POST /v1/environment-vault/passkeys/{credential_id}/used", write(change(func(ctx context.Context, account string, r *http.Request, _ func(any) bool) error {
		return service.VaultPasskeyUsed(ctx, account, r.PathValue("credential_id"))
	})))
	mux.Handle("DELETE /v1/environment-vault/passkeys/{credential_id}", write(change(func(ctx context.Context, account string, r *http.Request, _ func(any) bool) error {
		return service.RemoveVaultPasskey(ctx, account, r.PathValue("credential_id"))
	})))
}
