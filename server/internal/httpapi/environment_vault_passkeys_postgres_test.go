package httpapi

import (
	"net/http"
	"strings"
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
	f.exec(t, `INSERT INTO environment_password_vaults(account_id,generation,document_id,envelope) VALUES($1,1,'sha256:'||repeat('0',64),'x')`, f.user)
	f.exec(t, `INSERT INTO environment_vault_passkeys(account_id,credential_id,name,salt,public_key,signature,wrapped_key)
 VALUES($1,'abc','Mac',decode(repeat('00',32),'hex'),'p',decode(repeat('00',64),'hex'),'w')`, f.user)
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
		// pb wraps a new password for them: it gets their public keys, and no wrapped key.
		if status, _, body := f.do(t, http.MethodGet, "/v1/environment-vault/passkey-keys", bearer, ""); status != http.StatusOK || !strings.Contains(body, `"public_key"`) || strings.Contains(body, "wrapped") {
			t.Errorf("%s: passkey-keys = %d %s", name, status, body)
		}
	}
}
