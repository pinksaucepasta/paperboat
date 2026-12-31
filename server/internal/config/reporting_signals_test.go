package config

import (
	"context"
	"testing"
)

func TestReportingSignalDefaults(t *testing.T) {
	r := Default().Reporting
	if r.LogsEnabled == nil || !*r.LogsEnabled || r.MetricsEnabled == nil || *r.MetricsEnabled || r.TracesSampleRate == nil || *r.TracesSampleRate != DefaultTracesSampleRate || r.WorkerStallTimeout != 0 {
		t.Fatalf("reporting signal defaults = %+v", r)
	}
	bad := Default()
	bad.Reporting.TracesSampleRate = new(1.01)
	if bad.Validate() == nil {
		t.Fatal("a sample rate above 1 was accepted")
	}
}

func TestReportingFleetConfiguration(t *testing.T) {
	for _, scenario := range []struct {
		region, instance string
		invalid          bool
	}{
		{"", "", false}, {"mumbai", "slot-01", false}, {"eu-central", "slot-64", false},
		{"mumbai", "", true}, {"", "slot-01", true}, {"mumbai", "slot-65", true}, {"host.private.example", "slot-01", true},
	} {
		cfg, err := Load(context.Background(), LoadOptions{LookupEnv: func(key string) (string, bool) {
			switch key {
			case "PAPERBOAT_SENTRY_REGION":
				return scenario.region, true
			case "PAPERBOAT_SENTRY_INSTANCE":
				return scenario.instance, true
			}
			return "", false
		}})
		if err == nil {
			err = cfg.Validate()
		}
		if (err != nil) != scenario.invalid {
			t.Fatalf("fleet %q/%q err=%v", scenario.region, scenario.instance, err)
		}
		if err == nil && (cfg.Reporting.Region != scenario.region || cfg.Reporting.Instance != scenario.instance) {
			t.Fatal("fleet configuration lost")
		}
	}
}

func TestReportingHealthMonitorRequiresExplicitEnabledReporting(t *testing.T) {
	c := Default()
	c.Reporting.HealthMonitor = "paperboat-health"
	if c.Validate() == nil {
		t.Fatal("monitor enabled without reporting")
	}
	c.Reporting.Enabled = true
	c.Reporting.Release = "test"
	c.Secrets.SentryDSN = "https://public@example.test/1"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Reporting.HealthMonitor = "private.example.test"
	if c.Validate() == nil {
		t.Fatal("invalid monitor accepted")
	}
}
