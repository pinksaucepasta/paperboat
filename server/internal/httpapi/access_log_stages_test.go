package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

// The access log line carries the steps a handler marks, so a slow request names where its time went.
func TestAccessLogCarriesHandlerStages(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	handler := accessLogWithHealth(logger, nil, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverdiagnostics.Stage(r.Context(), "attach_proof")
		serverdiagnostics.Stage(r.Context(), "attach_tx")
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/runtime/carrier-attachment", nil))
	line := out.String()
	for _, field := range []string{`"msg":"http_request"`, `"attach_proof_ms":`, `"attach_tx_ms":`, `"duration_ms":`} {
		if !strings.Contains(line, field) {
			t.Fatalf("access log line %s lacks %s", line, field)
		}
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("want exactly one log line, got %q", line)
	}
}

// A fast answer is not logged, except one whose timing went to the tracker: its reference has to lead to a line.
func TestAccessLogKeepsATimedRequest(t *testing.T) {
	for _, sampled := range []bool{true, false} {
		client, err := sentry.NewClient(sentry.ClientOptions{EnableTracing: true, TracesSampler: func(sentry.SamplingContext) float64 { return map[bool]float64{true: 1}[sampled] }})
		if err != nil {
			t.Fatal(err)
		}
		span := sentry.StartSpan(sentry.SetHubOnContext(t.Context(), sentry.NewHub(client, sentry.NewScope())), "test")
		var out bytes.Buffer
		accessLogWithHealth(slog.New(slog.NewTextHandler(&out, nil)), nil, nil, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(span.Context(), http.MethodGet, "/v1/machines", nil))
		if logged := out.Len() > 0; logged != sampled {
			t.Fatalf("sampled %v: logged %v", sampled, logged)
		}
	}
}
