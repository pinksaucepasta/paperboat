package errorreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

func failureReceiver(t *testing.T) (*httptest.Server, func() string) {
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	}))
	t.Cleanup(server.Close)
	return server, func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(bodies, "\n") }
}

func failureReporter(url string) *Reporter {
	transport := sentry.NewHTTPTransport()
	transport.BufferSize = 8
	return newSignalReporter(strings.Replace(url, "http://", "http://public@", 1)+"/1", "test-release", transport, false, true, 0)
}

// A failure on a real path is counted by reason and uploaded as a delta; nothing personal from the
// error text reaches the upload.
func TestFailureDeltasCountByReasonWithoutPersonalData(t *testing.T) {
	server, body := failureReceiver(t)
	r := failureReporter(server.URL)
	private := errors.New("dial alice@example.com on laptop-alice.local 203.0.113.7 /home/alice/project")
	for i := 0; i < 3; i++ {
		r.ObserveFailure(context.Background(), "paperboat-daemon", "peer_stream", "peer_connect", "native_private_failed", private)
	}
	r.CaptureFailure(context.Background(), "paperboat-daemon", "preview_attachment", "lifecycle", "service_failed", private)
	r.failures.mu.Lock()
	pending := len(r.failures.counts)
	r.failures.mu.Unlock()
	if pending != 2 {
		t.Fatalf("pending reasons = %d, want 2", pending)
	}
	r.Flush(context.Background())
	joined := body()
	for _, want := range []string{FailureMetric, "native_private_failed", "service_failed", "peer_connect"} {
		if !strings.Contains(joined, want) {
			t.Errorf("upload missing %q", want)
		}
	}
	// IP addresses are kept on purpose (privacy page: error reports include IP addresses); a home path keeps only
	// "/home/<user>", so the user name is what must not appear.
	for _, secret := range []string{"alice", "example.com", "laptop"} {
		if strings.Contains(joined, secret) {
			t.Errorf("upload contains personal data %q", secret)
		}
	}
	r.failures.mu.Lock()
	defer r.failures.mu.Unlock()
	if len(r.failures.counts) != 0 {
		t.Fatal("uploaded deltas were not cleared")
	}
}

// Distinct reasons are bounded and one upload sends at most failureUploadLimit, keeping the rest.
func TestFailureTallyBounded(t *testing.T) {
	server, _ := failureReceiver(t)
	r := failureReporter(server.URL)
	defer r.Flush(context.Background())
	for i := 0; i < failureKeysLimit+10; i++ {
		r.tallyFailure(Fault{Component: "paperboat-daemon", Operation: fmt.Sprint("op", i), Stage: "lifecycle", Code: "service_failed", Cause: "internal", Outcome: "failed"})
	}
	if r.FailuresDropped() != 10 {
		t.Fatal("overflow was not counted")
	}
	r.uploadFailures()
	r.failures.mu.Lock()
	left := len(r.failures.counts)
	r.failures.mu.Unlock()
	if left != failureKeysLimit-failureUploadLimit {
		t.Fatalf("left = %d, want %d", left, failureKeysLimit-failureUploadLimit)
	}
}

// A GlitchTip that never answers does not block counting or uploading.
func TestFailureUploadNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	r := failureReporter(server.URL)
	start := time.Now()
	for i := 0; i < 1000; i++ {
		r.ObserveFailure(context.Background(), "paperboat-daemon", "relay", "local_gateway", "local_gateway_failed", errors.New("x"))
		r.uploadFailures()
	}
	r.Flush(context.Background())
	if elapsed := time.Since(start); elapsed > 3*flushLimit {
		t.Fatalf("counting and uploading took %s", elapsed)
	}
}

// Off in the config (pb config set telemetry off) disables everything; PB_SENTRY_ENABLED
// still works and wins as the older alias.
func TestReportingOffSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"diagnostics":{"telemetry":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_CONFIG", path)
	t.Setenv("PB_SENTRY_ENABLED", "")
	t.Setenv("PB_TELEMETRY", "")
	t.Setenv("PB_SENTRY_DSN", "https://public@example.invalid/1")
	t.Setenv("PB_SENTRY_RELEASE", "test-release")
	if on, source := ReportingChoice(); on || source != "config" {
		t.Fatalf("choice = %t %s, want off from config", on, source)
	}
	if FromEnvironment().Enabled() {
		t.Fatal("config off still built an enabled reporter")
	}
	var nilReporter *Reporter
	nilReporter.tallyFailure(Fault{Outcome: "failed"})
	(&Reporter{}).tallyFailure(Fault{Outcome: "failed"})
	t.Setenv("PB_SENTRY_ENABLED", "false")
	if on, source := ReportingChoice(); on || source != "env" {
		t.Fatalf("choice = %t %s, want off from env", on, source)
	}
	if err := os.WriteFile(path, []byte(`{"diagnostics":{"telemetry":"on"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if on, _ := ReportingChoice(); on {
		t.Fatal("PB_SENTRY_ENABLED=false did not win over config on")
	}
	t.Setenv("PB_SENTRY_ENABLED", "")
	if on, source := ReportingChoice(); !on || source != "config" {
		t.Fatalf("choice = %t %s, want on from config", on, source)
	}
	t.Setenv("PB_TELEMETRY", "0")
	if on, source := ReportingChoice(); on || source != "env" {
		t.Fatalf("PB_TELEMETRY=0: choice = %t %s", on, source)
	}
	t.Setenv("PB_TELEMETRY", "bogus")
	if on, _ := ReportingChoice(); on {
		t.Fatal("unrecognised PB_TELEMETRY left telemetry on")
	}
	t.Setenv("PB_TELEMETRY", "1")
	t.Setenv("PB_SENTRY_ENABLED", "false")
	if on, _ := ReportingChoice(); !on {
		t.Fatal("PB_TELEMETRY=1 did not win over the alias")
	}
}
