package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Somebody signs up on the page that pb opened and has to wait: pb hears it at its next question, and only pb.
func TestPbHearsThatTheAccountWaits(t *testing.T) {
	const page = "https://console.example.test"
	accounts := &signin.Service{Key: "test-encryption-key-for-own-accounts", ConsoleOrigin: page}
	var router http.Handler
	store, _ := newAuthIntegrationRouter(t, func(o *Options) {
		o.Config.HTTP.BrowserLoginOrigin, o.Config.HTTP.AllowedOrigins = page, []string{page}
		o.Auth.UseOwnAccounts()
		accounts.Auth, accounts.Devices, o.SignIn = o.Auth, o.DeviceAuth, accounts
		router = NewRouter(*o)
	})
	accounts.Store, accounts.Teams = store, teams.NewService(store)
	ctx := context.Background()
	rules := signinrules.Default()
	rules.Registrations = signinrules.RegistrationsEveryone
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return signinrules.Store(ctx, tx, rules, "test") }); err != nil {
		t.Fatal(err)
	}
	send := func(path string, body any, code string) (int, string) {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", page)
		if code != "" {
			r.Header.Set(userCodeHeader, code)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	cli := config.Default().CLIAuth
	start := func() (device, user string) {
		status, body := send("/v1/auth/device/authorize", map[string]any{"client_id": cli.ClientID, "client_label": "Laptop", "device_type": "desktop", "os": "linux", "scopes": cli.AllowedScopes}, "")
		var out struct {
			Data struct {
				DeviceCode string `json:"device_code"`
				UserCode   string `json:"user_code"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Data.DeviceCode == "" {
			t.Fatalf("%d %s", status, body)
		}
		return out.Data.DeviceCode, out.Data.UserCode
	}
	poll := func(device string) (int, string) {
		return send("/v1/auth/device/token", map[string]any{"client_id": cli.ClientID, "device_code": device}, "")
	}
	mine, code := start()
	others, _ := start()
	email := "waiting-" + uuid.NewString()[:8] + "@example.test"
	if status, body := send("/v1/auth/password/sign-up", map[string]string{"email": email, "name": "New", "password": "a long enough passphrase 7"}, code); status != 200 || !strings.Contains(body, `"waiting"`) || strings.Contains(body, "user_") {
		t.Fatalf("sign-up: %d %s", status, body)
	}
	if status, body := poll(mine); status != 403 || !strings.Contains(body, `"approval_pending"`) {
		t.Fatalf("pb: %d %s", status, body)
	}
	if status, body := poll(others); status != 400 || !strings.Contains(body, `"authorization_pending"`) {
		t.Fatalf("another pb: %d %s", status, body)
	}
}
