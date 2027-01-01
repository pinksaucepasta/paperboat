package app

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// outsideProvider is a sign-in provider that is never asked.
type outsideProvider struct{ SignIn }

// Whoever adds a machine hears of it, in the console without a mail server and by mail with one, however people sign in.
func TestANewMachineIsToldToItsPersonInBothSetupsPostgres(t *testing.T) {
	cfg := config.Default()
	cfg.Mail.ConsoleOrigin, cfg.Mail.SiteURL = "https://console.example.test", "https://example.test"
	cfg.HTTP.BrowserLoginOrigin = "https://console.example.test"
	cfg.Secrets.EncryptionKey, cfg.Secrets.SessionKeys = "machine-notice-encryption-key", []string{"machine-notice-session-key"}
	t.Cleanup(func() { planlimits.Configure(config.Default().Billing.Limits, "") })
	speeds := controlplane.PlanSpeeds{Workspace: nobodySlowed{}, RelayPool: nobodySlowed{}, Plans: func(context.Context, []string) (map[string][]limits.Plan, error) { return nil, nil }}
	for _, setup := range []struct {
		name, help string
		edition    Edition
	}{
		{"own accounts", "ask", Edition{}},
		{"outside provider", "contact support", Edition{Parts: func(Core) (Parts, error) {
			return Parts{SignIn: outsideProvider{}, Billing: planlimits.Everything{}, PlanSpeeds: speeds}, nil
		}}},
	} {
		t.Run(setup.name, func(t *testing.T) {
			ctx := t.Context()
			configureAppTestDatabase(t, &cfg) // the core refuses a database that the full server used
			application, err := New(Options{Edition: setup.edition, Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = application.db.Close() })
			person := fmt.Sprintf("notice_%d", time.Now().UnixNano())
			if _, err = application.db.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@example.test',true,'active')`, person); err != nil {
				t.Fatal(err)
			}
			devices := auth.NewDeviceService(application.db, audit.NewWriter(application.db), cfg.CLIAuth, cfg.Secrets.SessionKeys)
			devices.ConfigureAuthorizationEncryptionKey(cfg.Secrets.EncryptionKey)
			grant, err := devices.Authorize(ctx, auth.DeviceAuthorizationInput{ClientID: cfg.CLIAuth.ClientID, ClientLabel: "notice", DeviceType: "desktop", OS: "linux", Scopes: cfg.CLIAuth.AllowedScopes})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = devices.Decide(ctx, grant.UserCode, person, true, ""); err != nil {
				t.Fatal(err)
			}
			tokens, err := devices.Poll(ctx, auth.DeviceTokenInput{ClientID: cfg.CLIAuth.ClientID, DeviceCode: grant.DeviceCode})
			if err != nil {
				t.Fatal(err)
			}
			add := func(alias string) {
				t.Helper()
				key, _, err := ed25519.GenerateKey(nil)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, "/v1/machines/setup", strings.NewReader(`{"alias":"`+alias+`","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+base64.RawURLEncoding.EncodeToString(key)+`","runtime_versions":{"pb":"test"}}`))
				request.Header.Set("Authorization", "Bearer "+tokens.AccessToken)
				request.Header.Set("Content-Type", "application/json")
				answer := httptest.NewRecorder()
				application.Handler().ServeHTTP(answer, request)
				if answer.Code != http.StatusOK {
					t.Fatalf("add %s: %d %s", alias, answer.Code, answer.Body)
				}
			}
			told := func(where, query, alias string) {
				t.Helper()
				var text string
				if err := application.db.SQL().QueryRowContext(ctx, query, person).Scan(&text); err != nil {
					t.Fatalf("%s: %v", where, err)
				}
				for _, want := range []string{"A new machine was added to your account", alias, setup.help} {
					if !strings.Contains(text, want) {
						t.Errorf("%s does not say %q: %s", where, want, text)
					}
				}
			}
			add("studio")
			told("the console", `SELECT title||' '||body FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=$1`, "studio")
			defer mailtest.On(t, application.db)()
			add("laptop")
			told("the mail", `SELECT payload::text FROM paperboat.transactional_mail_outbox WHERE payload::text LIKE '%'||$1||'@example.test%'`, "laptop")
		})
	}
}
