package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// Every 5xx is reported exactly once, whether its handler reported it through the error writer, through its own
// capture, or not at all; a deliberate 5xx answer and a client that left are not reported.
func TestEvery5xxIsReportedExactlyOnce(t *testing.T) {
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		reports int
		line    []string
	}{
		"error writer": {func(w http.ResponseWriter, r *http.Request) {
			writeError(w, r, http.StatusServiceUnavailable, "control_unavailable", "Unavailable.", errors.New("broken"))
		}, 1, []string{"status=503", "code=control_unavailable"}},
		"own capture": {func(w http.ResponseWriter, r *http.Request) {
			supportreport.CaptureFromContext(context.WithoutCancel(r.Context()), "paperboat-server", "http_edge", "http_handler", "control_unavailable", errors.New("broken"))
			w.WriteHeader(http.StatusServiceUnavailable)
		}, 1, []string{"status=503"}},
		"bare 500": {func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "store failed", http.StatusInternalServerError)
		}, 1, []string{"status=500"}},
		"bare 502": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, 1, []string{"status=502"}},
		"deliberate": {func(w http.ResponseWriter, r *http.Request) {
			httpaccess.MarkReported(r.Context())
			w.WriteHeader(http.StatusServiceUnavailable)
		}, 0, []string{"status=503"}},
		"not found": {func(w http.ResponseWriter, r *http.Request) { NotOnThisServer(w, r) }, 0, []string{"status=404", "code=not_on_this_server"}},
		"panic":     {func(http.ResponseWriter, *http.Request) { panic("boom") }, 1, []string{"status=500", "code=panic"}},
	} {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		previous := slog.Default()
		slog.SetDefault(logger)
		handler := supportMiddleware(nil, logger, accessLogWithHealth(logger, nil, nil, recoverer(logger, test.handler)))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/test", nil))
		slog.SetDefault(previous)
		out := logs.String()
		// Both of the reporter's log messages: captureSupportFailure's and CaptureFromContext's.
		if got := strings.Count(out, `msg="HTTP operation failed"`) + strings.Count(out, `msg="operation failed"`); got != test.reports {
			t.Errorf("%s: %d reports, want %d: %s", name, got, test.reports, out)
		}
		if got := strings.Count(out, "msg=http_request "); got != 1 {
			t.Errorf("%s: %d end lines: %s", name, got, out)
		}
		for _, want := range append(test.line, "support_reference="+recorder.Header().Get("Support-Reference")) {
			if !strings.Contains(out, want) {
				t.Errorf("%s: logs lack %q: %s", name, want, out)
			}
		}
	}
}

func TestUnreported5xxOfAClientThatLeftIsNotReported(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	ctx, cancel := context.WithCancel(context.Background())
	handler := supportMiddleware(nil, logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/test", nil).WithContext(ctx))
	if strings.Contains(logs.String(), "operation failed") {
		t.Fatalf("reported a client that left: %s", logs.String())
	}
}
