package app

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

func TestOnlyAProductionServerTakesLiveStripeKeys(t *testing.T) {
	cfg := config.Default()
	if newStripeClient(cfg) != nil {
		t.Fatal("a Stripe client without a key")
	}
	cfg.Secrets.StripeAPIKey = "sk_live_test"
	for env, live := range map[config.Environment]bool{config.EnvironmentProduction: true, config.EnvironmentDevelopment: false, config.EnvironmentTest: false} {
		cfg.Environment = env
		if got := newStripeClient(cfg).(billing.HTTPStripeClient).AllowLive; got != live {
			t.Errorf("%s: AllowLive = %v", env, got)
		}
	}
}
