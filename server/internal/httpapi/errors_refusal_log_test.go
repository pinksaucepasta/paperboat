package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A refusal is one end line that names its code, and the registered pattern in place of the path's ids.
func TestRefusalsLogTheirCode(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	previous := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(previous)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/machines/{machine_id}/exec-descriptor", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusConflict, "machine_not_ready", "Machine is not ready for execution.")
	})
	handler := supportMiddleware(nil, logger, accessLog(logger, mux, matchedRoute(mux)))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/machines/machine_x/exec-descriptor", nil))
	line := buf.String()
	for _, want := range []string{"msg=http_request", "status=409", "code=machine_not_ready", "path=/v1/machines/{machine_id}/exec-descriptor", "support_reference=support_", "correlation_id=", "duration_ms="} {
		if !strings.Contains(line, want) {
			t.Fatalf("end line lacks %s: %q", want, line)
		}
	}
	if strings.Count(line, "\n") != 1 || strings.Contains(line, "machine_x") {
		t.Fatalf("want one line without the request's own path: %q", line)
	}
}
