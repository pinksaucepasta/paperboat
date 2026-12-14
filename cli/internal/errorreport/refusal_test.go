package errorreport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/getsentry/sentry-go"
)

// The tracker answering 429 error_usage_exceeded (2026-12 prod: every event refused, nothing visible locally) must
// reach the reporter's record through the production constructor and transport.
func TestExportRefusalKeepsStatusAndReason(t *testing.T) {
	var refuse atomic.Bool
	refuse.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if refuse.Load() {
			w.Header().Set("X-Sentry-Rate-Limits", "60:default;error;security;attachment:organization:error_usage_exceeded")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	send := func() *Reporter {
		transport := sentry.NewHTTPTransport()
		transport.BufferSize = queueCapacity
		transport.Timeout = flushLimit
		r := newSignalReporter(strings.Replace(server.URL, "http://", "http://public@", 1)+"/1", "test", transport, false, false, 0)
		// A defect of ours: the expected-cause gate keeps it, so it reaches the tracker (a refused connection would not).
		r.CaptureFailure(context.Background(), "pb", "connect", "peer_connect", "transport_failed", errors.New("frame decode"))
		r.Flush(context.Background())
		return r
	}
	r := send()
	if got := r.ExportRefusal(); got != "429:error_usage_exceeded" || r.SDKHTTPFailures() == 0 {
		t.Fatalf("refusal=%q failures=%d", got, r.SDKHTTPFailures())
	}
	refuse.Store(false)
	if got := send().ExportRefusal(); got != "" {
		t.Fatalf("an accepted export left refusal %q", got)
	}
}
