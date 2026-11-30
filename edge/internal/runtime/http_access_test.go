package runtime

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// The edge's wrapper: a visitor's name is only a digest, a 5xx nothing else reported is a fault once, and an error
// page, a reporter's own report or a health state add no second one.
func TestHTTPDiagnosticHandlerEndLinesAndReports(t *testing.T) {
	var lines bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
	defer slog.SetDefault(previous)
	reporter, err := reporting.NewOrDisabled("paperboat-edge")
	if err != nil {
		t.Fatal(err)
	}
	defer reporter.Close()
	for name, test := range map[string]struct {
		handler http.HandlerFunc
		faults  int
	}{
		"bare 502": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(httpaccess.ErrorCodeHeader, "upstream_unavailable")
			w.WriteHeader(http.StatusBadGateway)
		}, 1},
		"reported by the handler": {func(w http.ResponseWriter, r *http.Request) {
			reporter.ObserveFailure(r.Context(), "control_request", io.ErrUnexpectedEOF)
			w.WriteHeader(http.StatusBadGateway)
		}, 1},
		"error page": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(httpaccess.PageReferenceHeader, "support_10000000-0000-4000-8000-000000000002")
			w.WriteHeader(http.StatusServiceUnavailable)
		}, 0},
		"not found": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }, 0},
	} {
		lines.Reset()
		handler := httpDiagnosticHandler(context.Background(), "gateway", reporter, test.handler)
		request := httptest.NewRequest(http.MethodGet, "/private-path", nil)
		request.Host = "private-name.preview.example.test"
		stderr := captureStderr(t, func() { handler.ServeHTTP(httptest.NewRecorder(), request) })
		line := lines.String()
		if strings.Count(line, `"msg":"`+httpaccess.Message+`"`) != 1 || !strings.Contains(line, `"server":"gateway"`) || !strings.Contains(line, `"name":"`+httpaccess.HostDigest(request.Host)+`"`) {
			t.Fatalf("%s: end line %q", name, line)
		}
		if strings.Contains(line+stderr, "private-") {
			t.Fatalf("%s: a name or path leaked: %q %q", name, line, stderr)
		}
		if got := strings.Count(stderr, `"schema"`); got != test.faults {
			t.Fatalf("%s: %d faults, want %d: %q", name, got, test.faults, stderr)
		}
	}
}

// A proxied application's own 5xx is logged and is not an edge failure.
func TestHTTPDiagnosticHandlerDoesNotReportTheUpstreamsOwn5xx(t *testing.T) {
	var lines bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
	defer slog.SetDefault(previous)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(httpaccess.ErrorCodeHeader, "app_says_so")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer origin.Close()
	target, _ := url.Parse(origin.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		httpaccess.MarkUpstream(response.Request.Context())
		return nil
	}
	handler := httpDiagnosticHandler(context.Background(), "gateway", nil, proxy)
	stderr := captureStderr(t, func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	})
	if line := lines.String(); !strings.Contains(line, `"upstream":true`) || strings.Contains(line, "app_says_so") {
		t.Fatalf("end line %q", line)
	}
	if strings.Contains(stderr, `"schema"`) {
		t.Fatalf("the application's 500 was reported: %q", stderr)
	}
}
