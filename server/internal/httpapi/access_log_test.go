package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 53 of 56 production 503s on 2026-11-05 (51 runtime-machine-services/authorize, a lease renew, a
// peer-network/config) were requests whose client had hung up: the handler's database call failed with
// context.Canceled and fell to its 503 default. Such an answer is logged 499 (client closed request);
// a 503 the server chose while the client still waited stays 503.
func TestAccessLogRecordsAHungUpClientAs499(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	handler := accessLogWithHealth(logger, nil, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusServiceUnavailable, "machine_services_unavailable", "Machine services are temporarily unavailable.", r.Context().Err())
	}))
	for name, want := range map[string]string{"client hung up": "status=499", "client waiting": "status=503"} {
		logs.Reset()
		ctx, cancel := context.WithCancel(context.Background())
		if name == "client hung up" {
			cancel()
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/runtime-machine-services/authorize", nil).WithContext(ctx))
		cancel()
		if !strings.Contains(logs.String(), want) || "status="+strconv.Itoa(w.Code) != want {
			t.Fatalf("%s: response %d, log %q; want %s", name, w.Code, logs.String(), want)
		}
	}
}

func TestAccessLogRecordsRequestAndResponseBytes(t *testing.T) {
	var logs bytes.Buffer
	handler := accessLogWithHealth(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), nil, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0123456789"))
		_, _ = w.Write([]byte("abc"))
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/machines", strings.NewReader("12345")))
	if !strings.Contains(logs.String(), "request_bytes=5") || !strings.Contains(logs.String(), "response_bytes=13") {
		t.Fatalf("log %q lacks request_bytes=5 response_bytes=13", logs.String())
	}
}

// A request that failed or was slow is an Info line; one that was answered, or a stream held open, is a Debug line.
func TestAccessLogKeepsFailedAndSlowRequestsAtInfo(t *testing.T) {
	for _, c := range []struct {
		name      string
		status    int
		elapsed   time.Duration
		streaming bool
		want      slog.Level
	}{
		{"answered", 200, 40 * time.Millisecond, false, slog.LevelDebug},
		{"not modified", 304, time.Millisecond, false, slog.LevelDebug},
		{"long poll", 204, 25 * time.Second, true, slog.LevelDebug},
		{"slow", 200, 1100 * time.Millisecond, false, slog.LevelInfo},
		{"refused", 404, time.Millisecond, false, slog.LevelInfo},
		{"refused stream", 401, time.Millisecond, true, slog.LevelInfo},
		{"failed", 503, time.Millisecond, false, slog.LevelInfo},
	} {
		if got := accessLogLevel(c.status, c.elapsed, c.streaming); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	var logs bytes.Buffer
	status := http.StatusOK
	handler := accessLogWithHealth(slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/machines", nil))
	status = http.StatusConflict
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/machines", nil))
	if strings.Count(logs.String(), "msg=http_request") != 1 || !strings.Contains(logs.String(), "status=409") {
		t.Fatalf("want only the refused request at the default level: %q", logs.String())
	}
}
