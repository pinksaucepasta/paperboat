package ee

import (
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestOnlyAProductionServerTakesLiveStripeKeys(t *testing.T) {
	cfg, s := config.Default(), settings.New()
	cfg.Extension = s
	if newStripeClient(cfg) != nil {
		t.Fatal("a Stripe client without a key")
	}
	s.Secrets.StripeAPIKey = "sk_live_test"
	for env, live := range map[config.Environment]bool{config.EnvironmentProduction: true, config.EnvironmentDevelopment: false, config.EnvironmentTest: false} {
		cfg.Environment = env
		if got := newStripeClient(cfg).(billing.HTTPStripeClient).AllowLive; got != live {
			t.Errorf("%s: AllowLive = %v", env, got)
		}
	}
}

func TestServingNeedsTheWorkOSCredentialsAndNotStripe(t *testing.T) {
	cfg, s := config.Default(), settings.New()
	cfg.Extension = s
	if err := checkServe(cfg); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_WORKOS_CLIENT_ID and PAPERBOAT_WORKOS_API_KEY") {
		t.Fatalf("serve without WorkOS credentials = %v", err)
	}
	if ready(s) == nil {
		t.Fatal("missing required identity provider was ignored")
	}
	s.Secrets.WorkOSClientID, s.Secrets.WorkOSAPIKey = "client_test", "sk_test_configured"
	if err := checkServe(cfg); err != nil {
		t.Fatal(err)
	}
	if err := ready(s); err != nil {
		t.Fatalf("optional payment setup blocked the server: %v", err)
	}
	if verifier := newSignIn(cfg); verifier.ClientID != "client_test" || verifier.APIKey != "sk_test_configured" {
		t.Fatal("WorkOS code exchange is not configured with the client ID and API key")
	}
	cfg.Environment = config.EnvironmentProduction
	if err := checkServe(cfg); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_PRIVACY_URL") {
		t.Fatalf("production billing server without PAPERBOAT_PRIVACY_URL = %v", err)
	}
	cfg.Mail.PrivacyURL = "https://site.example.test/legal/privacy/"
	if err := checkServe(cfg); err != nil {
		t.Fatalf("production billing server with PAPERBOAT_PRIVACY_URL = %v", err)
	}
	// A self-hosted server (no plans) has no CheckServe and starts in production without PAPERBOAT_PRIVACY_URL.
	noPlans := cfg.WithoutPlans()
	noPlans.Mail.PrivacyURL = ""
	if err := checkServe(noPlans); err != nil {
		t.Fatalf("server without plans required PAPERBOAT_PRIVACY_URL = %v", err)
	}
}

// The image with server/ee names its own settings; the core image does not, so pbh refuses them there.
func TestOnlyThisImageNamesTheHostedServicesSettings(t *testing.T) {
	core, err := config.Names(nil)
	if err != nil {
		t.Fatal(err)
	}
	full, err := config.Names(settings.New())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PAPERBOAT_WORKOS_API_KEY", "PAPERBOAT_STRIPE_API_KEY"} {
		if !slices.Contains(full.Secrets, name) || slices.Contains(append(core.Plain, core.Secrets...), name) {
			t.Errorf("%s: core %v, with ee %v", name, slices.Contains(core.Secrets, name), slices.Contains(full.Secrets, name))
		}
	}
	if !slices.Contains(full.Plain, "PAPERBOAT_BILLING_STRIPE_TAX") || len(full.Secrets) <= len(core.Secrets) || len(core.Secrets) == 0 {
		t.Errorf("core %v, with ee %v", core, full)
	}
}
