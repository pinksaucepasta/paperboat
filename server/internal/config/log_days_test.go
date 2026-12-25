package config

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A self-hoster sets how long the logs are kept, in days, in the settings file; a server without plans keeps 365 days of
// audit log and 90 of network log when nothing is set.
func TestLogDaysFromTheSettingsFile(t *testing.T) {
	load := func(env map[string]string) (Config, error) {
		return Load(context.Background(), LoadOptions{LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	}
	for _, tc := range []struct {
		audit, network         string
		wantAudit, wantNetwork int
	}{
		{"", "", 365, 90},
		{"730", "", 730, 90},
		{"30", "", 30, 30}, // a shorter audit log takes the network log with it
		{"", "14", 365, 14},
		{"", "60", 365, 60},   // above the Free plan's 30 days
		{"", "100", 365, 100}, // above the Pro plan's 90 days
		{"60", "60", 60, 60},
	} {
		cfg, err := load(map[string]string{"PAPERBOAT_AUDIT_LOG_DAYS": tc.audit, "PAPERBOAT_NETWORK_LOG_DAYS": tc.network})
		if err != nil {
			t.Fatal(err)
		}
		// The server validates the settings as loaded, before it knows whether it has plans.
		if err := cfg.Business.validate(); err != nil || cfg.Business.AuditRetentionFree != 30*day || cfg.Business.FlowRetentionPro != 30*day {
			t.Errorf("audit %q network %q changes a plan: %+v, %v", tc.audit, tc.network, cfg.Business, err)
		}
		b := cfg.WithoutPlans().Business
		if err := b.validate(); err != nil || b.AuditRetentionFree != time.Duration(tc.wantAudit)*day || b.FlowRetentionFree != time.Duration(tc.wantNetwork)*day {
			t.Errorf("audit %q network %q: kept %v and %v, %v", tc.audit, tc.network, b.AuditRetentionFree, b.FlowRetentionFree, err)
		}
	}
	for name, value := range map[string]string{"PAPERBOAT_AUDIT_LOG_DAYS": "29", "PAPERBOAT_NETWORK_LOG_DAYS": "0"} {
		if _, err := load(map[string]string{name: value}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
	}
	for _, value := range []string{"ninety", "3651"} {
		if _, err := load(map[string]string{"PAPERBOAT_AUDIT_LOG_DAYS": value}); err == nil {
			t.Errorf("audit log days %q accepted", value)
		}
	}
	cfg, err := load(map[string]string{"PAPERBOAT_AUDIT_LOG_DAYS": "30", "PAPERBOAT_NETWORK_LOG_DAYS": "31"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Business.validate(); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_NETWORK_LOG_DAYS") {
		t.Errorf("a network log longer than the audit log: %v", err)
	}
}
