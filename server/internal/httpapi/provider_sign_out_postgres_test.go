package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin/oidclogintest"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

// A provider is no browser: it sends no Origin, cookie or CSRF token, and passes everything that stands before the routes.
func TestAProviderSignsOutThroughTheWholeRouter(t *testing.T) {
	const key = "test-encryption-key-for-own-accounts"
	f := oidclogintest.New(t)
	accounts := &signin.Service{Key: key, OIDC: &oidclogin.Client{HTTP: f.Client(), Key: key}}
	var router http.Handler
	store, _ := newAuthIntegrationRouter(t, func(o *Options) {
		accounts.Auth, accounts.Devices = o.Auth, o.DeviceAuth
		o.SignIn = accounts
		router = NewRouter(*o)
	})
	accounts.Store = store
	ctx := context.Background()
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash,role,status) VALUES('operator_test','operator_test@test.invalid','unused test login','admin','disabled') ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	secret := "client secret"
	p, err := accounts.AddProvider(ctx, "operator_test", signin.ProviderInput{Name: "Company", Issuer: f.URL, ClientID: "client", ClientSecret: &secret, On: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accounts.RemoveProvider(context.Background(), "operator_test", p.ID) })
	if err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES('user_signout','user_signout','signout@example.test','active')`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at,method) VALUES('session_signout','user_signout','hash-signout','csrf-signout',now()+interval '1 hour',$1)`, p.ID+":lisa:laptop")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		token string
		code  int
		open  bool
	}{{"a.b.c", http.StatusBadRequest, true}, {f.LogoutToken(map[string]any{"sid": "laptop"}), http.StatusOK, false}} {
		r := httptest.NewRequest(http.MethodPost, "/v1/auth/providers/"+p.ID+"/sign-out", strings.NewReader(url.Values{"logout_token": {c.token}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var open bool
		if err = store.Pool().QueryRow(ctx, `SELECT revoked_at IS NULL FROM paperboat.sessions WHERE id='session_signout'`).Scan(&open); err != nil {
			t.Fatal(err)
		}
		if w.Code != c.code || open != c.open {
			t.Fatalf("%d, session open %v: %s", w.Code, open, w.Body)
		}
	}
}
