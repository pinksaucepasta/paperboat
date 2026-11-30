package reporting

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func TestRequiredAndUnconfiguredModes(t *testing.T) {
	for _, c := range []struct {
		value    string
		required bool
	}{{"", false}, {"0", false}, {"false", false}, {"1", true}, {"true", true}, {"yes please", true}} {
		t.Setenv(RequiredEnv, c.value)
		if Required() != c.required {
			t.Fatalf("%q: Required() = %v", c.value, Required())
		}
		off, on := &Reporter{}, &Reporter{enabled: true}
		if off.Unconfigured() != c.required || on.Unconfigured() || (*Reporter)(nil).Unconfigured() != c.required {
			t.Fatalf("%q: unconfigured off=%v on=%v", c.value, off.Unconfigured(), on.Unconfigured())
		}
	}
}

// An invalid or missing DSN leaves the reporter disabled, which a required deployment must see.
func TestMissingOrInvalidDSNIsUnconfiguredWhenRequired(t *testing.T) {
	t.Setenv(RequiredEnv, "1")
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
	t.Setenv("PAPERBOAT_SENTRY_RELEASE", "test.1")
	t.Setenv("PAPERBOAT_SENTRY_DSN", "")
	for _, file := range []string{"", t.TempDir() + "/missing"} {
		t.Setenv("PAPERBOAT_SENTRY_DSN_FILE", file)
		r, err := NewOrDisabled("paperboat-edge")
		if err == nil || !r.Unconfigured() {
			t.Fatalf("file %q: err=%v unconfigured=%v", file, err, r.Unconfigured())
		}
	}
	t.Setenv("PAPERBOAT_SENTRY_DSN", "http://not-https.invalid/1")
	if r, err := NewOrDisabled("paperboat-relay"); err == nil || !r.Unconfigured() {
		t.Fatalf("invalid DSN: err=%v", err)
	}
}

func TestLogUnconfiguredRepeatsOnlyWhenRequiredAndDisabled(t *testing.T) {
	run := func(r *Reporter) string {
		out := &lockedBuffer{}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		r.LogUnconfigured(ctx, slog.New(slog.NewJSONHandler(out, nil)), "paperboat-edge", 20*time.Millisecond)
		return out.String()
	}
	t.Setenv(RequiredEnv, "1")
	got := run(&Reporter{})
	if strings.Count(got, `"msg":"reporting_unconfigured"`) < 2 || !strings.Contains(got, `"level":"ERROR"`) {
		t.Fatalf("log = %q", got)
	}
	if got := run(&Reporter{enabled: true}); got != "" {
		t.Fatalf("enabled reporter logged %q", got)
	}
	t.Setenv(RequiredEnv, "")
	if got := run(&Reporter{}); got != "" {
		t.Fatalf("optional reporting logged %q", got)
	}
}
