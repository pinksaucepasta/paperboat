package config

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// captureLockWarning routes the process logger into a buffer and returns a function that waits for the diagnostic
// worker and returns what it wrote. It swaps a global, so it refuses parallel tests.
func captureLockWarning(t *testing.T) func() string {
	t.Helper()
	t.Setenv("PB_TEST_CAPTURES_SLOG", "1") // panics in a parallel test
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := diagnosticlog.Flush(ctx); err != nil {
			t.Fatalf("flush diagnostic log: %v", err)
		}
		return out.String()
	}
}

func requireLockTimeoutWarning(t *testing.T, logged string, want ...string) {
	t.Helper()
	if !strings.Contains(logged, `level=WARN msg="credential lock timed out"`) {
		t.Fatalf("no credential lock timeout warning in %q", logged)
	}
	for _, w := range want {
		if !strings.Contains(logged, w) {
			t.Errorf("warning %q lacks %q", logged, w)
		}
	}
}
