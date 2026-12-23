package ee

import (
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
}
