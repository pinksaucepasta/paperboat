package errorreport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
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
		r.CaptureFailure(context.Background(), "pb", "connect", "peer_connect", "transport_failed", syscall.ECONNREFUSED)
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

func TestRefusalOfBoundsTheHeader(t *testing.T) {
	for header, want := range map[string]string{
		"":                                     "503",
		"60:error:organization":                "503",
		"60:error:organization:Quota Exceeded": "503",
		"60:error::" + strings.Repeat("a", 65): "503",
		"60:error:organization:error_usage_exceeded,5:log_item:project:x": "503:error_usage_exceeded",
	} {
		got := refusalOf(&http.Response{StatusCode: 503, Header: http.Header{"X-Sentry-Rate-Limits": {header}}})
		if got == nil || *got != want {
			t.Errorf("header %q: got %v, want %q", header, got, want)
		}
	}
	if refusalOf(&http.Response{StatusCode: 202}) != nil {
		t.Error("accepted answer reported as a refusal")
	}
}
