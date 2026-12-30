package httpapi

import (
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The passkeys that open the vault, and their wrapped keys, are for the person's browser session alone.
func TestVaultPasskeysRefuseEveryToken(t *testing.T) {
	f := newTokenWorkspaceFixture(t, func(store *db.DB, o *Options) {
		o.EnvironmentVariables = environment.NewService(store, "http://127.0.0.1:8080")
	})
	for name, bearer := range f.credentials(t, workspace.Scope{ID: "personal"}) {
		for _, route := range [][2]string{
			{http.MethodGet, "/v1/environment-vault/passkeys"}, {http.MethodPost, "/v1/environment-vault/passkeys"},
			{http.MethodPatch, "/v1/environment-vault/passkeys/abc"}, {http.MethodDelete, "/v1/environment-vault/passkeys/abc"},
			{http.MethodPost, "/v1/environment-vault/passkeys/abc/used"}, {http.MethodPost, "/v1/environment-vault/passkey-offer/answer"},
		} {
			if status, code, body := f.do(t, route[0], route[1], bearer, `{}`); status != http.StatusForbidden && status != http.StatusUnauthorized {
				t.Errorf("%s: %s %s = %d %s %s", name, route[0], route[1], status, code, body)
			}
		}
	}
}
