package config

import (
	"context"
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadOverlaysEnvAndSecretFiles(t *testing.T) {
	files := map[string][]byte{
		"/run/secrets/encryption": []byte("secret-from-file\n"),
	}
	env := map[string]string{
		"PAPERBOAT_STRIPE_PERSONAL_PORTAL_CONFIGURATION_ID": "bpc_personal",
		"PAPERBOAT_STRIPE_TEAM_PORTAL_CONFIGURATION_ID":     "bpc_team",
		"PAPERBOAT_ENV":                      "test",
		"PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN": "local.example.test",
		"PAPERBOAT_DOMAIN":                   "preview.example.test",
		"PAPERBOAT_PREVIEW_BASE_DOMAIN":      "preview.example.test",
		"PAPERBOAT_HTTP_ADDRESS":             "127.0.0.1:9090",
		"PAPERBOAT_ENCRYPTION_KEY_FILE":      "/run/secrets/encryption",
		"PAPERBOAT_SESSION_KEYS":             "one,two",
		"PAPERBOAT_CONFIG_SYNC_MODE":         "read_only",
	}
	cfg, err := Load(context.Background(), LoadOptions{
		LookupEnv: func(key string) (string, bool) {
			v, ok := env[key]
			return v, ok
		},
		ReadFile: func(path string) ([]byte, error) {
			return files[path], nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Billing.PersonalPortalConfigurationID != "bpc_personal" || cfg.Billing.TeamPortalConfigurationID != "bpc_team" {
		t.Fatal("workspace portal configuration environment mapping lost")
	}
	if cfg.Environment != EnvironmentTest {
		t.Fatalf("environment = %q", cfg.Environment)
	}
	if cfg.LocalAccessBaseDomain != "local.example.test" {
		t.Fatalf("local access domain = %q", cfg.LocalAccessBaseDomain)
	}
	if cfg.Preview.BaseDomain != "preview.example.test" {
		t.Fatalf("preview base domain = %q", cfg.Preview.BaseDomain)
	}
	if cfg.HTTP.Address != "127.0.0.1:9090" {
		t.Fatalf("address = %q", cfg.HTTP.Address)
	}
	if cfg.Secrets.EncryptionKey != "secret-from-file" {
		t.Fatalf("encryption key was not loaded from secret file")
	}
	if got := strings.Join(cfg.Secrets.SessionKeys, ","); got != "one,two" {
		t.Fatalf("session keys = %q", got)
	}
	if cfg.ConfigSync.Mode != "read_only" {
		t.Fatalf("config sync rollout was not loaded from env: %#v", cfg.ConfigSync)
	}
}

func TestValidationRejectsInvalidRuntimeBaseDomain(t *testing.T) {
	cfg := Default()
	cfg.RuntimeBaseDomain = "https://runtime.example.test/path"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "runtime_base_domain") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestValidationRejectsInvalidPreviewAndTunnelBaseDomains(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{name: "preview URL", mutate: func(cfg *Config) { cfg.Preview.BaseDomain = "https://preview.example.test" }, want: "preview.base_domain"},
		{name: "tunnel port", mutate: func(cfg *Config) { cfg.Tunnel.BaseDomain = "tunnels.example.test:443" }, want: "tunnel.base_domain"},
		{name: "tunnel single label", mutate: func(cfg *Config) { cfg.Tunnel.BaseDomain = "localhost" }, want: "tunnel.base_domain"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := Default()
			test.mutate(&cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("validation error = %v", err)
			}
		})
	}
}

func TestValidationRejectsInvalidTerminalSessionAlertThreshold(t *testing.T) {
	cfg := Default()
	cfg.TerminalSessions.MaxAttemptsBeforeAlert = 0
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "terminal_sessions") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestValidationAcceptsAllowlistFirstManifestConfiguration(t *testing.T) {
	for _, mutate := range []func(*Config){
		func(cfg *Config) { cfg.ConfigSync.Mode = "read_only" },
	} {
		cfg := Default()
		mutate(&cfg)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("manifest configuration rejected: %v", err)
		}
	}
}

func TestValidationRejectsConfigSyncPoliciesHelpersCannotConsume(t *testing.T) {
	tests := map[string]func(*Config){
		"file size":        func(cfg *Config) { cfg.ConfigSync.MaxFileBytes = 100<<20 + 1 },
		"batch size":       func(cfg *Config) { cfg.ConfigSync.MaxBatchBytes = 500<<20 + 1 },
		"manifest bytes":   func(cfg *Config) { cfg.ConfigSync.ManifestMaxBytes = 4<<20 + 1 },
		"manifest lines":   func(cfg *Config) { cfg.ConfigSync.ManifestMaxLines = 65537 },
		"manifest pattern": func(cfg *Config) { cfg.ConfigSync.ManifestMaxPatternBytes = 8193 },
		"debounce":         func(cfg *Config) { cfg.ConfigSync.Debounce = 5*time.Minute + 1 },
		"push interval":    func(cfg *Config) { cfg.ConfigSync.MinPushInterval = 24*time.Hour + 1 },
		"push floor":       func(cfg *Config) { cfg.ConfigSync.MinPushInterval = cfg.ConfigSync.Debounce - 1 },
		"dirty delay":      func(cfg *Config) { cfg.ConfigSync.MaxDirtyDelay = cfg.ConfigSync.Debounce - 1 },
		"poll interval":    func(cfg *Config) { cfg.ConfigSync.RemotePollInterval = time.Hour + 1 },
		"retry limit":      func(cfg *Config) { cfg.ConfigSync.RetryLimit = 21 },
		"flush timeout":    func(cfg *Config) { cfg.ConfigSync.ShutdownFlushTimeout = 10*time.Minute + 1 },
		"summary limit":    func(cfg *Config) { cfg.ConfigSync.SummaryLimit = 1001 },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("helper-incompatible config sync policy was accepted")
			}
		})
	}
}

func TestProductionValidationRejectsMissingProvidersAndWeakSecrets(t *testing.T) {
	cfg := Default()
	cfg.Environment = EnvironmentProduction
	cfg.HTTP.PublicBaseURL = "https://pb.example.test"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected production validation error")
	}
	got := err.Error()
	for _, want := range []string{"production provider secrets", "production secrets"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in validation error %q", want, got)
		}
	}
}

func validProductionConfig() Config {
	cfg := Default()
	cfg.Environment = EnvironmentProduction
	cfg.Domain = "example.test"
	cfg.HTTP.PublicBaseURL = "https://pb.example.test"
	cfg.ReleaseBaseURL = "https://get.example.test"
	cfg.Secrets.SessionKeys = []string{"0123456789abcdef0123456789abcdef"}
	cfg.Secrets.EncryptionKey = "abcdef0123456789abcdef0123456789"
	cfg.Secrets.WorkOSAPIKey = "workos-api-key"
	cfg.Secrets.WorkOSClientID = "workos-client-id"
	cfg.Secrets.GitHubClientID = "github-client-id"
	cfg.Secrets.GitHubClientSecret = "github-client-secret"
	cfg.GitHub.AppID, cfg.GitHub.AppSlug = "12345", "paperboat-test"
	cfg.Secrets.EdgeControlCredential = "edge-control-credential-0123456789"
	cfg.LocalAccessBaseDomain = "local.example.test"
	cfg.ReleaseDirectory = "/srv/paperboat-releases"
	cfg.ReleaseBaseURL = "https://get.example.test"
	cfg.Preview.BaseDomain = "preview.example.test"
	cfg.Tunnel.BaseDomain = "preview.example.test"
	cfg.CLIAuth.MintActiveKeyID = "current"
	cfg.Secrets.MintSigningKeys = []string{"current:" + base64.RawURLEncoding.EncodeToString(make([]byte, 32))}
	cfg.Diagnostics.ObjectEndpoint = "https://diagnostics.example.test"
	cfg.Diagnostics.ObjectRegion = "fsn1"
	cfg.Diagnostics.ObjectBucket = "paperboat-diagnostics"
	cfg.Secrets.DiagnosticsAccessKey = "diagnostics-access-key"
	cfg.Secrets.DiagnosticsSecretKey = "diagnostics-secret-key"
	cfg.Certificates = Certificates{
		Enabled:                         true,
		DirectoryURL:                    "https://acme.example.test/directory",
		Issuer:                          "letsencrypt",
		Challenge:                       "dns-01",
		AccountKeyReference:             "secret://acme/account",
		MasterKeyReference:              "secret://paperboat/master",
		DNSProvider:                     "cloudflare",
		DNSZoneID:                       "zone_01",
		PublicDNSZoneID:                 "zone_01",
		DNSTokenReference:               "secret://cloudflare/dns",
		ChallengeZone:                   "challenges.example.test",
		CAAResolver:                     "127.0.0.1:53",
		DistributionCredentialReference: "secret://edge/distribution",
		OwnerID:                         "server_01",
	}
	return cfg
}

func TestProductionWorkOSRequiresClientIDAndAPIKey(t *testing.T) {
	cfg := validProductionConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("client ID and API key should configure real WorkOS: %v", err)
	}
	cfg.Secrets.WorkOSAPIKey = ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "production provider secrets") {
		t.Fatalf("missing WorkOS API key accepted: %v", err)
	}
}

// Config sync is a feature: production runs without GitHub OAuth, but never with half of it.
func TestProductionGitHubOAuthIsOptionalButPaired(t *testing.T) {
	cfg := validProductionConfig()
	cfg.Secrets.GitHubClientID, cfg.Secrets.GitHubClientSecret = "", ""
	cfg.GitHub.AppID, cfg.GitHub.AppSlug = "", ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("production without GitHub OAuth refused: %v", err)
	}
	cfg.Secrets.GitHubClientID = "github-client-id"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "GitHub client ID and secret") {
		t.Fatalf("a GitHub client ID without its secret accepted: %v", err)
	}
}

func TestDevelopmentWorkOSCredentialsFailClosed(t *testing.T) {
	cfg := Default()
	cfg.Secrets.WorkOSClientID = "client_test"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "configured together") {
		t.Fatalf("partial WorkOS credentials accepted: %v", err)
	}
	cfg.Secrets.WorkOSAPIKey = "sk_test_configured"
	cfg.Providers.WorkOS.BaseURL = "http://untrusted.example"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "WorkOS base URL") {
		t.Fatalf("unsafe WorkOS endpoint accepted: %v", err)
	}
	cfg.Providers.WorkOS.BaseURL = "https://api.workos.com"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid WorkOS configuration rejected: %v", err)
	}
}

func TestProductionValidationRequiresManagedCertificates(t *testing.T) {
	cfg := validProductionConfig()
	cfg.Certificates.Enabled = false
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "managed certificates are required in production") {
		t.Fatalf("disabled production certificate runtime error = %v", err)
	}
}

func TestProductionValidationAllowsConnectedUserRepositoryAccessWithoutGitHubApp(t *testing.T) {
	cfg := validProductionConfig()
	cfg.GitHub.AppID = ""
	cfg.ConfigSync.Mode = "disabled"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled config sync rejected classic OAuth: %v", err)
	}
	cfg.ConfigSync.Mode = "read_only"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("enabled config sync rejected connected-user credentials: %v", err)
	}
}

func TestGitHubAppRequiresItsSlug(t *testing.T) {
	cfg := validProductionConfig()
	for _, slug := range []string{"", "Not A Slug", "evil/../path"} {
		cfg.GitHub.AppSlug = slug
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "github.app_slug") {
			t.Fatalf("slug %q accepted: %v", slug, err)
		}
	}
	cfg.GitHub.AppSlug = "paperboat-test"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid slug rejected: %v", err)
	}
}

func TestValidationRequiresPostgres(t *testing.T) {
	cfg := Default()
	cfg.Database.Driver = "memory"
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected validation error")
	}
	got := err.Error()
	if !strings.Contains(got, "database.driver") {
		t.Fatalf("expected database.driver in validation error %q", got)
	}
}

func TestValidationRejectsInvalidCLIAuthURLAndTrustedProxyCIDR(t *testing.T) {
	for _, raw := range []string{"dashboard.example.com/cli/authorize", "ftp://dashboard.example.com/cli/authorize", "://bad"} {
		cfg := Default()
		cfg.CLIAuth.VerificationURL = raw
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cli_auth.verification_url") {
			t.Fatalf("verification URL %q error = %v", raw, err)
		}
	}
	for _, raw := range []string{"dashboard.example.com/machines", "ftp://dashboard.example.com/machines", "://bad"} {
		cfg := Default()
		cfg.CLIAuth.MachinesURL = raw
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "cli_auth.machines_url") {
			t.Fatalf("machines URL %q error = %v", raw, err)
		}
	}
	cfg := Default()
	cfg.HTTP.TrustedProxyCIDRs = []string{"not-a-cidr"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "trusted_proxy_cidrs") {
		t.Fatalf("trusted proxy error = %v", err)
	}
}

func TestValidationRequiresCLIAndPreviewTunnelScopes(t *testing.T) {
	for _, missing := range []string{
		"machines:read", "machines:connect", "previews:read", "previews:write",
		"tunnels:read", "tunnels:write", "operations:read", "operations:write",
	} {
		t.Run(missing, func(t *testing.T) {
			cfg := Default()
			filtered := make([]string, 0, len(cfg.CLIAuth.AllowedScopes)-1)
			for _, scope := range cfg.CLIAuth.AllowedScopes {
				if scope != missing {
					filtered = append(filtered, scope)
				}
			}
			cfg.CLIAuth.AllowedScopes = filtered
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "cli_auth.allowed_scopes") || !strings.Contains(err.Error(), missing) {
				t.Fatalf("missing scope %q validation error = %v", missing, err)
			}
		})
	}

	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default CLI enrollment scopes rejected: %v", err)
	}
}

func TestValidationAcceptsAbsoluteCLIAuthURLAndTrustedProxyCIDR(t *testing.T) {
	cfg := Default()
	cfg.CLIAuth.VerificationURL = "https://dashboard.example.com/cli/authorize"
	cfg.CLIAuth.MachinesURL = "https://dashboard.example.com/dashboard/machines"
	cfg.HTTP.TrustedProxyCIDRs = []string{"10.0.0.0/8", "2001:db8::/32"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRedactedJSONDoesNotExposeSecrets(t *testing.T) {
	cfg := Default()
	cfg.Secrets.EncryptionKey = "super-secret-encryption-key"
	cfg.Secrets.StripeAPIKey = "stripe-test-key-secret"
	cfg.Secrets.StripeWebhookSecret = "stripe-webhook-secret"
	cfg.Secrets.EdgeControlCredential = "edge-control-credential-secret"
	cfg.Secrets.GitHubClientID = "github-client-id-secret"
	cfg.Secrets.GitHubClientSecret = "github-client-secret"
	cfg.Secrets.SMTPPassword = "smtp-password-secret"
	cfg.Secrets.MintSigningKeys = []string{"current:mint-signing-private-value"}
	wantMintSigningKeys := append([]string(nil), cfg.Secrets.MintSigningKeys...)
	cfg.Secrets.DiagnosticsAccessKey = "diagnostics-access-private-value"
	cfg.Secrets.DiagnosticsSecretKey = "diagnostics-secret-private-value"
	out := cfg.RedactedJSON()
	if !reflect.DeepEqual(cfg.Secrets.MintSigningKeys, wantMintSigningKeys) {
		t.Fatal("redacting config mutated the configured mint signing keys")
	}
	if strings.Contains(out, "super-secret-encryption-key") ||
		strings.Contains(out, "stripe-test-key-secret") || strings.Contains(out, "stripe-webhook-secret") ||
		strings.Contains(out, "edge-control-credential-secret") ||
		strings.Contains(out, "github-client-id-secret") ||
		strings.Contains(out, "github-client-secret") ||
		strings.Contains(out, "smtp-password-secret") ||
		strings.Contains(out, "current:") || strings.Contains(out, "mint-signing-private-value") ||
		strings.Contains(out, "diagnostics-access-private-value") ||
		strings.Contains(out, "diagnostics-secret-private-value") ||
		strings.Contains(out, "private-value") {
		t.Fatal("redacted config leaked configured credentials")
	}
	if !strings.Contains(out, "supe") || !strings.Contains(out, "cret") {
		t.Fatalf("redacted config should retain diagnostic prefix/suffix: %s", out)
	}
}

func TestCertificatesValidationRequiresReferenceOnlyProductionInputs(t *testing.T) {
	cfg := Default()
	cfg.Certificates.Enabled = true
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "certificates.") {
		t.Fatalf("enabled certificates accepted incomplete configuration: %v", err)
	}
	cfg.Certificates = Certificates{
		Enabled:                         true,
		DirectoryURL:                    "https://acme.example.test/directory",
		Issuer:                          "letsencrypt",
		Challenge:                       "dns-01",
		AccountKeyReference:             "secret://acme/account",
		MasterKeyReference:              "secret://paperboat/master",
		DNSProvider:                     "cloudflare",
		DNSZoneID:                       "zone_01",
		PublicDNSZoneID:                 "zone_01",
		DNSTokenReference:               "secret://cloudflare/dns",
		ChallengeZone:                   "challenges.example.test",
		CAAResolver:                     "127.0.0.1:53",
		DistributionCredentialReference: "secret://edge/distribution",
		OwnerID:                         "server_01",
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid certificate configuration rejected: %v", err)
	}
	cfg.Certificates.DirectoryURL = "http://acme.example.test/directory"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "directory_url") {
		t.Fatalf("non-loopback HTTP ACME directory accepted: %v", err)
	}
}

func TestCertificatesEnvironmentReferencesOverlayWithoutSecretFields(t *testing.T) {
	cfg, err := Load(context.Background(), LoadOptions{
		LookupEnv: func(name string) (string, bool) {
			values := map[string]string{
				"PAPERBOAT_CERTIFICATES_ENABLED":                           "true",
				"PAPERBOAT_CERTIFICATES_DIRECTORY_URL":                     "https://acme.example.test/directory",
				"PAPERBOAT_CERTIFICATES_ISSUER":                            "letsencrypt",
				"PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE":             "secret://acme/account",
				"PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE":              "secret://paperboat/master",
				"PAPERBOAT_CERTIFICATES_DNS_PROVIDER":                      "cloudflare",
				"PAPERBOAT_CERTIFICATES_DNS_ZONE_ID":                       "zone_01",
				"PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID":                "zone_public",
				"PAPERBOAT_CERTIFICATES_DNS_TOKEN_REFERENCE":               "secret://cloudflare/dns",
				"PAPERBOAT_CERTIFICATES_CAA_RESOLVER":                      "127.0.0.1:53",
				"PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE": "secret://edge/distribution",
				"PAPERBOAT_CERTIFICATES_OWNER_ID":                          "server_01",
				"PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS":             "true",
				"PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL":                "http://127.0.0.1:8443/client/v4/",
			}
			value, ok := values[name]
			return value, ok
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Certificates.Enabled || cfg.Certificates.MasterKeyReference != "secret://paperboat/master" {
		t.Fatalf("certificate references were not overlaid: %#v", cfg.Certificates)
	}
	if !cfg.Certificates.ManageEdgeWildcards {
		t.Fatal("PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS was not read")
	}
	if cfg.Certificates.CloudflareAPIURL != "http://127.0.0.1:8443/client/v4/" {
		t.Fatal("PAPERBOAT_CERTIFICATES_CLOUDFLARE_API_URL was not read")
	}
	if !strings.Contains(cfg.RedactedJSON(), `"public_dns_zone_id": "zone_public"`) {
		t.Fatal("public zone must be independently configured")
	}
	if strings.Contains(cfg.RedactedJSON(), "secret-value") {
		t.Fatal("certificate configuration unexpectedly exposed a secret value")
	}
}

func TestValidationRejectsUnboundedSDKLimits(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		change      func(*Config)
	}{
		{"session rate", "rate_limits", func(c *Config) { c.RateLimits.SDKSessionPerMinute = 0 }},
		{"session burst", "rate_limits", func(c *Config) { c.RateLimits.SDKSessionBurst = 0 }},
		{"descriptor rate", "rate_limits", func(c *Config) { c.RateLimits.SDKDescriptorPerMinute = 0 }},
		{"descriptor burst", "rate_limits", func(c *Config) { c.RateLimits.SDKDescriptorBurst = 0 }},
		{"search rate", "rate_limits", func(c *Config) { c.RateLimits.SearchPerMinute = 0 }},
		{"search burst", "rate_limits", func(c *Config) { c.RateLimits.SearchBurst = 0 }},
		{"token sessions", "billing.limits.sdk", func(c *Config) { c.Billing.Limits.SDK.SessionsPerToken = 0 }},
		{"account sessions", "billing.limits.sdk", func(c *Config) { c.Billing.Limits.SDK.SessionsPerAccount = 1 }},
		{"token operations", "billing.limits.sdk", func(c *Config) { c.Billing.Limits.SDK.OperationsPerToken = 0 }},
		{"account operations", "billing.limits.sdk", func(c *Config) { c.Billing.Limits.SDK.OperationsPerAccount = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			tc.change(&c)
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatal("unbounded SDK configuration accepted")
			}
		})
	}
}

// F21-170: the bounds PLAN 3b lists are the defaults: config sync takes 5 MiB per file (25 MiB per batch) and a
// team audit export stops at one million rows.
// No amount for Free would mean no limit, also for a team whose plan ended.
func TestFreeTrafficMustBeANumber(t *testing.T) {
	c := Default()
	c.Billing.PersonalAllowanceBytes = nil
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "billing.personal_allowance_bytes") {
		t.Fatalf("a configuration without Free's traffic: %v", err)
	}
}

func TestDefaultScaleBounds(t *testing.T) {
	cfg := Default()
	if cfg.ConfigSync.MaxFileBytes != 5<<20 || cfg.ConfigSync.MaxBatchBytes != 25<<20 {
		t.Fatalf("config sync file/batch bytes = %d/%d, want 5 MiB/25 MiB", cfg.ConfigSync.MaxFileBytes, cfg.ConfigSync.MaxBatchBytes)
	}
	if cfg.Business.AuditExportMaxRows != 1_000_000 {
		t.Fatalf("audit export cap = %d rows, want 1,000,000", cfg.Business.AuditExportMaxRows)
	}
}

func TestBrowserLoginOriginTakesAListWithTheFirstAsPrimary(t *testing.T) {
	cfg := Default()
	env := map[string]string{"PAPERBOAT_BROWSER_LOGIN_ORIGIN": " https://app.example.test , https://dev.example.test,"}
	if err := overlayEnv(&cfg, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, nil); err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.BrowserLoginOrigin != "https://app.example.test" || len(cfg.HTTP.BrowserLoginExtraOrigins) != 1 || cfg.HTTP.BrowserLoginExtraOrigins[0] != "https://dev.example.test" {
		t.Fatalf("primary %q extras %v", cfg.HTTP.BrowserLoginOrigin, cfg.HTTP.BrowserLoginExtraOrigins)
	}
	if got := cfg.HTTP.TrustedBrowserOrigins(); len(got) != 2 || got[0] != "https://app.example.test" || got[1] != "https://dev.example.test" {
		t.Fatalf("trusted origins %v", got)
	}
	cfg.HTTP.BrowserLoginExtraOrigins = []string{"https://dev.example.test/path"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "browser_login_origin") {
		t.Fatalf("an extra origin with a path passed validation: %v", err)
	}
}

// The Automatic bound is the product's 2,000,000,000 bytes: the daemon and the edge refuse a larger policy, so the
// server refuses to publish one.
func TestValidationRejectsAnAutomaticBoundOver2GB(t *testing.T) {
	cfg := Default()
	cfg.Access.FileTransfer.AutomaticMaxBatchBytes = 2_000_000_001
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "file_transfer") {
		t.Fatalf("a bound over 2 GB validated: %v", err)
	}
}

func TestBrowserLoginOriginMustStayOutOfPreviewAndTunnelDomains(t *testing.T) {
	for _, origin := range []string{"https://customer.preview.example.test", "https://a.app.preview.example.test", "https://preview.example.test", "https://x.tunnels.example.test"} {
		cfg := Default()
		cfg.Preview.BaseDomain, cfg.Tunnel.BaseDomain = "preview.example.test", "tunnels.example.test"
		cfg.HTTP.BrowserLoginOrigin = origin
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "inside a preview or tunnel domain") {
			t.Fatalf("login origin %q: %v, want refusal", origin, err)
		}
	}
	cfg := Default()
	cfg.Preview.BaseDomain, cfg.Tunnel.BaseDomain = "preview.example.test", "tunnels.example.test"
	for _, origin := range []string{"https://app.example.test", "https://app.preview.example.test"} { // app. is a reserved label
		cfg.HTTP.BrowserLoginOrigin = origin
		if err := cfg.Validate(); err != nil && strings.Contains(err.Error(), "browser_login_origin") {
			t.Fatalf("console %q refused: %v", origin, err)
		}
	}
}

func TestBrowserLoginOriginMustBeWrittenAsABrowserSendsIt(t *testing.T) {
	for _, origin := range []string{"https://App.Example.Test", "https://app.example.test:443", "https://app.example.test.", "https://APP.PREVIEW.EXAMPLE.TEST"} {
		cfg := Default()
		cfg.Preview.BaseDomain = "preview.example.test"
		cfg.HTTP.BrowserLoginOrigin = origin
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "as a browser sends it") {
			t.Fatalf("login origin %q: %v, want refusal", origin, err)
		}
	}
	cfg := Default()
	cfg.HTTP.BrowserLoginOrigin = "https://app.example.test:8443"
	if err := cfg.Validate(); err != nil && strings.Contains(err.Error(), "browser_login_origin") {
		t.Fatalf("a non-default port refused: %v", err)
	}
}

// Relay speed per account is one setting per plan: Free 10 Mbit/s, paid (Pro, Team) 100; paid may not be slower than Free.
func TestFairUseRelaySpeedPerPlan(t *testing.T) {
	fair := Default().Billing.FairUse
	if fair.RelayMbitFree != 10 || fair.RelayMbitPaid != 100 || !fair.valid() {
		t.Fatalf("defaults: free %v, paid %v, valid %v; want 10, 100, true", fair.RelayMbitFree, fair.RelayMbitPaid, fair.valid())
	}
	fair.RelayMbitPaid = 5
	if fair.valid() {
		t.Fatal("a paid relay speed below Free's was accepted")
	}
}

// The tuning values live in Default(); the environment no longer changes them, so a stale server.env line is inert.
func TestTuningValuesAreNotReadFromEnvironment(t *testing.T) {
	removed := []string{
		"PAPERBOAT_INVITATION_LIFETIME_SECONDS", "PAPERBOAT_SENTRY_LOGS_ENABLED", "PAPERBOAT_SENTRY_METRICS_ENABLED",
		"PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE", "PAPERBOAT_WORKER_STALL_TIMEOUT", "PAPERBOAT_BACKUP_DATABASE_ID",
		"PAPERBOAT_BACKUP_MAX_AGE_SECONDS", "PAPERBOAT_BACKUP_RESTORE_MAX_AGE_SECONDS", "PAPERBOAT_NODE_MONTHLY_TRAFFIC_BYTES",
		"PAPERBOAT_NODE_CAPACITY_LOAD_OUT_PERCENT", "PAPERBOAT_NODE_CAPACITY_LOAD_IN_PERCENT", "PAPERBOAT_DATABASE_DRIVER",
		"PAPERBOAT_CONFIG_SYNC_HOME", "PAPERBOAT_CONFIG_SYNC_POLICY_REVISION", "PAPERBOAT_CONFIG_SYNC_WARNING_REVISION",
		"PAPERBOAT_CONFIG_SYNC_MANIFEST_CONTRACT", "PAPERBOAT_CONFIG_SYNC_MAX_FILE_BYTES", "PAPERBOAT_CONFIG_SYNC_MAX_BATCH_BYTES",
		"PAPERBOAT_CONFIG_SYNC_DEBOUNCE", "PAPERBOAT_CONFIG_SYNC_MIN_PUSH_INTERVAL", "PAPERBOAT_CONFIG_SYNC_MAX_DIRTY_DELAY",
		"PAPERBOAT_CONFIG_SYNC_REMOTE_POLL_INTERVAL", "PAPERBOAT_CONFIG_SYNC_SHUTDOWN_FLUSH_TIMEOUT",
		"PAPERBOAT_CONFIG_SYNC_SHUTDOWN_GRACE_PERIOD", "PAPERBOAT_CONFIG_SYNC_SHUTDOWN_REPORT_TIMEOUT",
		"PAPERBOAT_CONFIG_SYNC_STALE_HEARTBEAT_AFTER", "PAPERBOAT_CONFIG_SYNC_MANIFEST_MAX_BYTES",
		"PAPERBOAT_CONFIG_SYNC_MANIFEST_MAX_LINES", "PAPERBOAT_CONFIG_SYNC_MANIFEST_MAX_PATTERN_BYTES",
		"PAPERBOAT_CONFIG_SYNC_RETRY_LIMIT", "PAPERBOAT_CONFIG_SYNC_SUMMARY_LIMIT", "PAPERBOAT_CLI_CLIENT_ID",
		"PAPERBOAT_CLI_ALLOWED_SCOPES", "PAPERBOAT_CLI_DEVICE_GRANT_LIFETIME", "PAPERBOAT_CLI_ACCESS_TOKEN_LIFETIME",
		"PAPERBOAT_CLI_REFRESH_TOKEN_LIFETIME", "PAPERBOAT_CLI_POLL_INTERVAL", "PAPERBOAT_CLI_SESSION_TOUCH_INTERVAL",
		"PAPERBOAT_MINT_JWKS_MAX_AGE", "PAPERBOAT_MINT_PROOF_LIFETIME", "PAPERBOAT_CLI_MAX_CLIENT_LABEL_LENGTH",
		"PAPERBOAT_CLI_NETWORK_REQUESTS_PER_MINUTE", "PAPERBOAT_CLI_GRANT_POLLS_PER_MINUTE",
		"PAPERBOAT_CLI_ACCOUNT_ACTIONS_PER_MINUTE", "PAPERBOAT_GITHUB_OAUTH_AUTHORIZE_URL", "PAPERBOAT_GITHUB_OAUTH_TOKEN_URL",
		"PAPERBOAT_GITHUB_OAUTH_SCOPES", "PAPERBOAT_GITHUB_CONFIG_REPO_NAME", "PAPERBOAT_GITHUB_CONFIG_REPO_BRANCH",
		"PAPERBOAT_WORKOS_BASE_URL", "PAPERBOAT_STRIPE_BASE_URL", "PAPERBOAT_GITHUB_BASE_URL", "PAPERBOAT_MAIL_ENDPOINT", "PAPERBOAT_MAIL_RECORD_ONLY", "PAPERBOAT_RESEND_API_KEY", "PAPERBOAT_RECEIPT_EMAIL_ENDPOINT", "PAPERBOAT_RECEIPT_EMAIL_FROM", "PAPERBOAT_RECEIPT_EMAIL_TOKEN",
		"PAPERBOAT_PREVIEW_SUBDOMAIN_PREFIX", "PAPERBOAT_BILLING_TOPUP_MAX_QUANTITY",
		"PAPERBOAT_MANAGED_SSH_CERTIFICATE_VALIDITY_HOURS", "PAPERBOAT_USER_MACHINES_OFFLINE_AFTER_SECONDS",
		"PAPERBOAT_USER_MACHINES_HELPER_LISTEN_PORT", "PAPERBOAT_BROWSER_SESSIONS_LOGIN_LIFETIME",
		"PAPERBOAT_BROWSER_SESSIONS_LOGIN_ROTATE_BEFORE", "PAPERBOAT_BROWSER_SESSIONS_RESOURCE_ABSOLUTE_LIFETIME",
		"PAPERBOAT_BROWSER_SESSIONS_RESOURCE_IDLE_LIFETIME", "PAPERBOAT_CERTIFICATES_LOCK_TTL",
		"PAPERBOAT_CERTIFICATES_DISTRIBUTION_TIMEOUT", "PAPERBOAT_CERTIFICATES_MAX_LIFETIME", "PAPERBOAT_CERTIFICATES_ACME_TIMEOUT",
		"PAPERBOAT_CERTIFICATES_PROPAGATION_TIMEOUT", "PAPERBOAT_CERTIFICATES_CLEANUP_TIMEOUT",
		"PAPERBOAT_CERTIFICATES_POLL_INTERVAL", "PAPERBOAT_CERTIFICATES_RETRY_BASE", "PAPERBOAT_CERTIFICATES_RETRY_MAX",
		"PAPERBOAT_CERTIFICATES_MAX_ATTEMPTS", "PAPERBOAT_FILE_TRANSFER_POLICY_JSON",
		"PAPERBOAT_TERMINAL_SESSIONS_MAX_ATTEMPTS_BEFORE_ALERT", "PAPERBOAT_TERMINAL_SESSIONS_OPERATION_TIMEOUT",
		"PAPERBOAT_TERMINAL_SESSIONS_RETRY_BACKOFF", "PAPERBOAT_TERMINAL_SESSIONS_WORKER_INTERVAL",
		"PAPERBOAT_PREVIEW_SHARED_FILE_MAX_BYTES", "PAPERBOAT_ACCESS_CONNECT_READY_TIMEOUT",
		"PAPERBOAT_ACCESS_CONNECT_POLL_INTERVAL", "PAPERBOAT_MAX_BODY_BYTES", "PAPERBOAT_DIAGNOSTICS_RETENTION",
	}
	junk := map[string]string{}
	for _, name := range removed {
		junk[name] = "not-a-value"
	}
	got, err := Load(context.Background(), LoadOptions{LookupEnv: func(k string) (string, bool) { v, ok := junk[k]; return v, ok }})
	if err != nil {
		t.Fatalf("a removed tuning name was still read: %v", err)
	}
	want, _ := Load(context.Background(), LoadOptions{LookupEnv: func(string) (string, bool) { return "", false }})
	if !reflect.DeepEqual(got, want) {
		t.Fatal("a removed tuning name still changed the configuration")
	}
}

func TestProductionRequiresReleaseBaseURL(t *testing.T) {
	cfg := validProductionConfig()
	cfg.ReleaseBaseURL = ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_RELEASE_BASE_URL") {
		t.Fatalf("production without a release URL: %v", err)
	}
}

func TestProductionRefusesARuntimeDomainOverlappingThePreviewOrTunnelDomain(t *testing.T) {
	for _, overlap := range []string{"preview.example.test", "runtime.preview.example.test", "example.test"} {
		cfg := validProductionConfig()
		cfg.RuntimeBaseDomain = overlap
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "PAPERBOAT_RUNTIME_BASE_DOMAIN") || !strings.Contains(err.Error(), "must not overlap") {
			t.Errorf("runtime %q: validation error = %v", overlap, err)
		}
	}
	cfg := validProductionConfig()
	cfg.RuntimeBaseDomain = "runtime.other.test"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a runtime domain outside the preview and tunnel domains: %v", err)
	}
}

func TestProductionRefusesASeparateTunnelDomain(t *testing.T) {
	cfg := validProductionConfig()
	cfg.Tunnel.BaseDomain = "tunnel.example.test"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "separate tunnel domain not supported yet") {
		t.Fatalf("validation error = %v", err)
	}
	cfg.Tunnel.BaseDomain = cfg.Preview.BaseDomain
	if err := cfg.Validate(); err != nil {
		t.Fatalf("equal preview and tunnel domains: %v", err)
	}
}

func TestMailSiteURLIsCheckedEvenWhenMailIsOff(t *testing.T) {
	m := TransactionalMail{InvitationLifetimeSeconds: 3600, SiteURL: "not-a-url"}
	if err := m.Validate(""); err == nil || !strings.Contains(err.Error(), "site_url") {
		t.Fatalf("a site URL that is no HTTPS origin was accepted with mail off: %v", err)
	}
	m.SiteURL = "https://site.example.test"
	if err := m.Validate(""); err != nil {
		t.Fatal(err)
	}
}
