package config

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// productionEnv carries every name production's server.env set on 2026-12-14 (names only; every value is a
// placeholder that keeps the relationships between production's values: one infrastructure domain, a separate
// console/brand domain, a separate preview/tunnel domain and a separate local-access domain).
func productionEnv() (map[string]string, map[string]string) {
	env := map[string]string{
		"PAPERBOAT_ENV":                                            "production",
		"PAPERBOAT_ALLOWED_ORIGINS":                                "https://ops.tailnet-example.test,https://example-site.test,https://app.example-site.test,https://admin.example.test",
		"PAPERBOAT_BROWSER_LOGIN_ORIGIN":                           "https://app.example-site.test,https://ops.tailnet-example.test,https://admin.example.test",
		"PAPERBOAT_CERTIFICATES_ACCOUNT_EMAIL":                     "",
		"PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE":             "secret://acme/account",
		"PAPERBOAT_CERTIFICATES_ACCOUNT_KID":                       "",
		"PAPERBOAT_CERTIFICATES_ACME_TIMEOUT":                      "5m",
		"PAPERBOAT_CERTIFICATES_CAA_RESOLVER":                      "1.1.1.1:53",
		"PAPERBOAT_CERTIFICATES_CHALLENGE_ZONE":                    "challenges.example.test",
		"PAPERBOAT_CERTIFICATES_CLEANUP_TIMEOUT":                   "1m",
		"PAPERBOAT_CERTIFICATES_DIRECTORY_URL":                     "https://acme-v02.api.letsencrypt.org/directory",
		"PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE": "secret://edge/distribution",
		"PAPERBOAT_CERTIFICATES_DISTRIBUTION_TIMEOUT":              "2m",
		"PAPERBOAT_CERTIFICATES_DNS_PROVIDER":                      "cloudflare",
		"PAPERBOAT_CERTIFICATES_DNS_TOKEN_REFERENCE":               "secret://cloudflare/dns",
		"PAPERBOAT_CERTIFICATES_DNS_ZONE_ID":                       "zone-infrastructure",
		"PAPERBOAT_CERTIFICATES_ENABLED":                           "true",
		"PAPERBOAT_CERTIFICATES_ISSUER":                            "letsencrypt",
		"PAPERBOAT_CERTIFICATES_LOCK_TTL":                          "5m",
		"PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS":             "true",
		"PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE":              "secret://paperboat/master",
		"PAPERBOAT_CERTIFICATES_MAX_ATTEMPTS":                      "5",
		"PAPERBOAT_CERTIFICATES_MAX_LIFETIME":                      "2160h",
		"PAPERBOAT_CERTIFICATES_OWNER_ID":                          "server_example",
		"PAPERBOAT_CERTIFICATES_POLL_INTERVAL":                     "10s",
		"PAPERBOAT_CERTIFICATES_PROPAGATION_TIMEOUT":               "5m",
		"PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID":                "zone-publications",
		"PAPERBOAT_CERTIFICATES_RETRY_BASE":                        "1m",
		"PAPERBOAT_CERTIFICATES_RETRY_MAX":                         "2m",
		"PAPERBOAT_CLI_VERIFICATION_URL":                           "https://app.example-site.test/cli/authorize",
		"PAPERBOAT_CONFIG_SYNC_MODE":                               "leased_writes",
		"PAPERBOAT_CONSOLE_CLIENT_IP_KEY":                          "console-client-ip-key-placeholder-0123456789",
		"PAPERBOAT_DATABASE_DSN":                                   "postgres://paperboat:placeholder@database.example.test:5432/paperboat",
		"PAPERBOAT_DIAGNOSTICS_ACCESS_KEY_FILE":                    "/run/secrets/diagnostics_access_key",
		"PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE":                   "true",
		"PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET":                      "paperboat-diagnostics",
		"PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT":                    "https://objects.example.test",
		"PAPERBOAT_DIAGNOSTICS_OBJECT_REGION":                      "fsn1",
		"PAPERBOAT_DIAGNOSTICS_RETENTION":                          "336h",
		"PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE":                    "/run/secrets/diagnostics_secret_key",
		"PAPERBOAT_EDGE_CONTROL_CREDENTIAL_FILE":                   "/run/secrets/paperboat_edge_control_credential",
		"PAPERBOAT_ENCRYPTION_KEY_FILE":                            "/run/secrets/paperboat_encryption_key",
		"PAPERBOAT_GITHUB_APP_ID":                                  "123456",
		"PAPERBOAT_GITHUB_APP_PRIVATE_KEY_FILE":                    "/run/secrets/paperboat_github_app_private_key",
		"PAPERBOAT_GITHUB_APP_SLUG":                                "paperboat-example",
		"PAPERBOAT_GITHUB_CLIENT_ID_FILE":                          "/run/secrets/paperboat_github_client_id",
		"PAPERBOAT_GITHUB_CLIENT_SECRET_FILE":                      "/run/secrets/paperboat_github_client_secret",
		"PAPERBOAT_HEALTH_REPORT_TOKEN_FILE":                       "/run/secrets/paperboat_health_report_token",
		"PAPERBOAT_HTTP_ADDRESS":                                   "0.0.0.0:8080",
		"PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN":                       "local-example.test",
		"PAPERBOAT_MACHINES_URL":                                   "https://app.example-site.test/machines",
		"PAPERBOAT_MAIL_ABUSE_MAILBOX":                             "abuse@mail.example-site.test",
		"PAPERBOAT_MAIL_CONSOLE_ORIGIN":                            "https://app.example-site.test",
		"PAPERBOAT_MAIL_ENDPOINT":                                  "https://api.resend.com/emails",
		"PAPERBOAT_MAIL_FROM":                                      "Paperboat <noreply@mail.example-site.test>",
		"PAPERBOAT_MAIL_RECORD_ONLY":                               "1",
		"PAPERBOAT_MAIL_SITE_URL":                                  "https://example-site.test",
		"PAPERBOAT_MINT_ACTIVE_KEY_ID":                             "current",
		"PAPERBOAT_MINT_SIGNING_KEYS_FILE":                         "/run/secrets/paperboat_mint_signing_keys",
		"PAPERBOAT_OPERATOR_EMAIL":                                 "operator@example.test",
		"PAPERBOAT_POSTHOG_CAPTURE_HOST":                           "https://eu.i.posthog.com",
		"PAPERBOAT_POSTHOG_CAPTURE_KEY":                            "phc_placeholder",
		"PAPERBOAT_POSTHOG_HOST":                                   "https://eu.posthog.com",
		"PAPERBOAT_POSTHOG_PERSONAL_API_KEY_FILE":                  "/run/secrets/paperboat_posthog_personal_api_key",
		"PAPERBOAT_POSTHOG_PROJECT_ID":                             "12345",
		"PAPERBOAT_PREVIEW_BASE_DOMAIN":                            "apps-example.test",
		"PAPERBOAT_PROVIDERS_FAKE_MODE":                            "true",
		"PAPERBOAT_PUBLIC_BASE_URL":                                "https://api.example.test",
		"PAPERBOAT_RELEASE_BASE_URL":                               "https://get.example.test",
		"PAPERBOAT_RELEASE_DIRECTORY":                              "/srv/paperboat-releases/current",
		"PAPERBOAT_RESEND_API_KEY_FILE":                            "/run/secrets/resend_api_key",
		"PAPERBOAT_RUNTIME_BASE_DOMAIN":                            "runtime.example.test",
		"PAPERBOAT_SENTRY_API_BASE_URL":                            "https://de.sentry.io",
		"PAPERBOAT_SENTRY_API_TOKEN_FILE":                          "/run/secrets/paperboat_sentry_api_token",
		"PAPERBOAT_SENTRY_DSN_FILE":                                "/run/secrets/paperboat_sentry_dsn",
		"PAPERBOAT_SENTRY_ENABLED":                                 "true",
		"PAPERBOAT_SENTRY_LOGS_ENABLED":                            "false",
		"PAPERBOAT_SENTRY_METRICS_ENABLED":                         "false",
		"PAPERBOAT_SENTRY_ORGANIZATION":                            "example-org",
		"PAPERBOAT_SENTRY_PROJECTS":                                "paperboat-server,paperboat-native",
		"PAPERBOAT_SESSION_KEYS_FILE":                              "/run/secrets/paperboat_session_keys",
		"PAPERBOAT_STATUS_NODES_TOKEN_FILE":                        "/run/secrets/paperboat_status_nodes_token",
		"PAPERBOAT_STRIPE_API_KEY_FILE":                            "/run/secrets/stripe_test_api_key",
		"PAPERBOAT_STRIPE_BASE_URL":                                "https://api.stripe.com",
		"PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID":        "bpc_personal",
		"PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID":            "bpc_team",
		"PAPERBOAT_STRIPE_WEBHOOK_SECRET_FILE":                     "/run/secrets/stripe_test_webhook_secret",
		"PAPERBOAT_TEST_FIXTURES_DOMAIN":                           "smoke.example.test",
		"PAPERBOAT_TEST_FIXTURES_TOKEN":                            "test-fixtures-token-placeholder-0123456789",
		"PAPERBOAT_TEST_FIXTURES_ZONE_ID":                          "zone-infrastructure",
		"PAPERBOAT_TRUSTED_PROXY_CIDRS":                            "fd7d:5062:6f61::/64,172.18.0.0/16,173.245.48.0/20",
		"PAPERBOAT_TUNNEL_BASE_DOMAIN":                             "apps-example.test",
		"PAPERBOAT_WORKOS_ACTIONS_SECRET_FILE":                     "/run/secrets/workos_actions_secret",
		"PAPERBOAT_WORKOS_API_KEY_FILE":                            "/run/secrets/paperboat_workos_api_key",
		"PAPERBOAT_WORKOS_BASE_URL":                                "https://api.workos.com",
		"PAPERBOAT_WORKOS_CLIENT_ID_FILE":                          "/run/secrets/paperboat_workos_client_id",
	}
	files := map[string]string{
		"/run/secrets/diagnostics_access_key":             "diagnostics-access",
		"/run/secrets/diagnostics_secret_key":             "diagnostics-secret-placeholder",
		"/run/secrets/paperboat_edge_control_credential":  "edge-control-credential-placeholder-0123456789",
		"/run/secrets/paperboat_encryption_key":           "encryption-key-placeholder-0123456789abcdef",
		"/run/secrets/paperboat_github_client_id":         "github-client-id",
		"/run/secrets/paperboat_github_client_secret":     "github-client-secret",
		"/run/secrets/paperboat_health_report_token":      "health-report-token-placeholder-0123456789",
		"/run/secrets/paperboat_mint_signing_keys":        "current:AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
		"/run/secrets/paperboat_posthog_personal_api_key": "phx_placeholder",
		"/run/secrets/resend_api_key":                     "re_placeholder",
		"/run/secrets/paperboat_sentry_api_token":         "sntrys_placeholder",
		"/run/secrets/paperboat_sentry_dsn":               "https://public@sentry.example.test/1",
		"/run/secrets/paperboat_session_keys":             "session-key-placeholder-0123456789abcdef",
		"/run/secrets/paperboat_status_nodes_token":       "status-nodes-token-placeholder-0123456789",
		"/run/secrets/stripe_test_api_key":                "sk_test_placeholder",
		"/run/secrets/stripe_test_webhook_secret":         "whsec_placeholder",
		"/run/secrets/workos_actions_secret":              "workos-actions-secret-placeholder-0123",
		"/run/secrets/paperboat_workos_api_key":           "sk_test_workos_placeholder",
		"/run/secrets/paperboat_workos_client_id":         "client_placeholder",
	}
	return env, files
}

func loadFixture(t *testing.T, env, files map[string]string) Config {
	t.Helper()
	cfg, err := Load(context.Background(), LoadOptions{
		LookupEnv: func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		ReadFile: func(path string) ([]byte, error) {
			if v, ok := files[path]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("no such file: " + path)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// productionDerived are today's production names whose values now come from Default() or PAPERBOAT_DOMAIN.
var productionDerived = []string{
	// tuning values in Default()
	"PAPERBOAT_CERTIFICATES_ACME_TIMEOUT", "PAPERBOAT_CERTIFICATES_CLEANUP_TIMEOUT", "PAPERBOAT_CERTIFICATES_DISTRIBUTION_TIMEOUT",
	"PAPERBOAT_CERTIFICATES_LOCK_TTL", "PAPERBOAT_CERTIFICATES_MAX_ATTEMPTS", "PAPERBOAT_CERTIFICATES_MAX_LIFETIME",
	"PAPERBOAT_CERTIFICATES_POLL_INTERVAL", "PAPERBOAT_CERTIFICATES_PROPAGATION_TIMEOUT", "PAPERBOAT_CERTIFICATES_RETRY_BASE",
	"PAPERBOAT_CERTIFICATES_RETRY_MAX", "PAPERBOAT_DIAGNOSTICS_RETENTION", "PAPERBOAT_MAIL_ENDPOINT", "PAPERBOAT_SENTRY_LOGS_ENABLED",
	"PAPERBOAT_SENTRY_METRICS_ENABLED", "PAPERBOAT_STRIPE_BASE_URL", "PAPERBOAT_WORKOS_BASE_URL",
	// derived from PAPERBOAT_DOMAIN, the API address and the console origin (the preview, tunnel, allowed-origin, site and mail-sender names stay explicit, as in production)
	"PAPERBOAT_CLI_VERIFICATION_URL", "PAPERBOAT_MACHINES_URL", "PAPERBOAT_MAIL_CONSOLE_ORIGIN",
	"PAPERBOAT_RUNTIME_BASE_DOMAIN", "PAPERBOAT_CERTIFICATES_CHALLENGE_ZONE",
	"PAPERBOAT_TEST_FIXTURES_DOMAIN", "PAPERBOAT_TEST_FIXTURES_ZONE_ID",
	// never read by the server
	"PAPERBOAT_PROVIDERS_FAKE_MODE", "PAPERBOAT_GITHUB_APP_PRIVATE_KEY_FILE",
}

// productionGoldenDropped are golden fields this change deleted or added on purpose.
var productionGoldenDropped = map[string][]string{
	"":            {"domain", "state_directory"},
	"access":      {"route_subdomain_prefix"},
	"config_sync": {"home_override", "shutdown_grace_period", "shutdown_report_timeout"},
}

// TestProductionConfigUnchanged loads today's production names, minus the derived ones, plus PAPERBOAT_DOMAIN, and
// compares the result with testdata/production_config.json: the configuration the loader before this change built
// from production's full environment (same placeholder values). The one edit to that capture is on purpose: five
// more reserved tunnel labels (get, runtime, local, challenges, smoke), the names a one-domain install derives.
func TestProductionConfigUnchanged(t *testing.T) {
	env, files := productionEnv()
	for _, name := range productionDerived {
		if _, ok := env[name]; !ok {
			t.Fatalf("%s is not a production name", name)
		}
		delete(env, name)
	}
	env["PAPERBOAT_DOMAIN"] = "apps-example.test"
	cfg := loadFixture(t, env, files)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Mail.SiteURL != "https://example-site.test" || !slices.Contains(cfg.HTTP.AllowedOrigins, "https://example-site.test") || cfg.Preview.BaseDomain != "apps-example.test" || cfg.Tunnel.BaseDomain != "apps-example.test" {
		t.Fatalf("production's explicit names changed: site %q origins %v preview %q tunnel %q", cfg.Mail.SiteURL, cfg.HTTP.AllowedOrigins, cfg.Preview.BaseDomain, cfg.Tunnel.BaseDomain)
	}
	got, want := goldenView(t, cfg), map[string]any{}
	b, err := os.ReadFile("testdata/production_config.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	// The derived order is fixed: the console origins (primary first), then the marketing site. The golden lists
	// the production env's own order; every reader checks membership only (httpapi/router_02.go cors,
	// operator_auth_handlers.go, billingReturnAllowed), so the set is what must not change.
	if wantOrder := append(cfg.HTTP.TrustedBrowserOrigins(), "https://example-site.test"); !slices.Equal(cfg.HTTP.AllowedOrigins, wantOrder) {
		t.Fatalf("derived allowed origins order = %v, want %v", cfg.HTTP.AllowedOrigins, wantOrder)
	}
	for _, view := range []map[string]any{got, want} {
		for section, keys := range productionGoldenDropped {
			target := view
			if section != "" {
				target = view[section].(map[string]any)
			}
			for _, key := range keys {
				delete(target, key)
			}
		}
		// Compared as a set (see above).
		origins := view["http"].(map[string]any)["allowed_origins"].([]any)
		slices.SortFunc(origins, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("production configuration changed:\n%s", gotJSON)
	}
}

func goldenView(t *testing.T, cfg Config) map[string]any {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	view := map[string]any{}
	if err := json.Unmarshal(b, &view); err != nil {
		t.Fatal(err)
	}
	return view
}
