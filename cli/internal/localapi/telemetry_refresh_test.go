package localapi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// daemonReporter is a reporter built the way the daemon builds it, installed as the process reporter.
func daemonReporter(t *testing.T) (reporter *errorreport.Reporter, set func(string)) {
	t.Helper()
	t.Setenv("PAPERBOAT_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	for _, key := range []string{"PB_TELEMETRY", "PB_SENTRY_ENABLED", "PB_SENTRY_DSN", "PB_SENTRY_RELEASE"} {
		t.Setenv(key, "")
	}
	t.Setenv("PB_SENTRY_LOGS_ENABLED", "false")
	t.Setenv("PB_SENTRY_METRICS_ENABLED", "false")
	t.Setenv("PB_SENTRY_TRACES_SAMPLE_RATE", "0")
	oldDSN, oldRelease := buildinfo.DefaultSentryDSN, buildinfo.DefaultSentryRelease
	buildinfo.DefaultSentryDSN, buildinfo.DefaultSentryRelease = "https://public@example.test/1", "paperboat:test"
	t.Cleanup(func() { buildinfo.DefaultSentryDSN, buildinfo.DefaultSentryRelease = oldDSN, oldRelease })
	set = func(value string) {
		cfg, err := config.Load("")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Diagnostics.Telemetry = value
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	reporter = errorreport.FromEnvironment()
	t.Cleanup(func() { reporter.Flush(context.Background()) })
	t.Cleanup(errorreport.Install(reporter))
	return reporter, set
}
