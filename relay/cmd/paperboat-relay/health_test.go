package main

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelayHealthReportingModes(t *testing.T) {
	for _, c := range []struct {
		name                       string
		enabled, required, serving bool
		status                     int
		metric                     string
		unconfigured               bool
	}{
		{"managed with DSN", true, true, true, 200, "paperboat_reporting_enabled 1\n", false},
		{"managed without DSN", false, true, true, 503, "paperboat_reporting_enabled 0\n", true},
		{"self-host without DSN", false, false, true, 200, "paperboat_reporting_enabled 0\n", false},
		{"not serving", true, false, false, 503, "paperboat_reporting_enabled 1\n", false},
	} {
		handler := healthHandler(c.enabled, c.required, func() bool { return c.serving })
		ready, metrics := httptest.NewRecorder(), httptest.NewRecorder()
		handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		handler.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if ready.Code != c.status || strings.Contains(ready.Body.String(), `"reporting_unconfigured"`) != c.unconfigured || metrics.Body.String() != c.metric {
			t.Fatalf("%s: %d %s / %q", c.name, ready.Code, ready.Body.String(), metrics.Body.String())
		}
	}
}

func TestRelayHealthListenerIsLoopbackOnlyAndNeverFatal(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&out, nil))
	serving := func() bool { return true }
	serveHealth("", false, false, serving, logger)() // optional reporting opens nothing and says nothing
	if out.Len() != 0 {
		t.Fatalf("log = %s", out.String())
	}
	for _, address := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0", "nonsense"} {
		out.Reset()
		serveHealth(address, true, true, serving, logger)()
		if !strings.Contains(out.String(), "relay_health_listener_unavailable") {
			t.Fatalf("%q was accepted", address)
		}
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := held.Addr().String()
	out.Reset()
	serveHealth(address, true, true, serving, logger)()
	if !strings.Contains(out.String(), "relay_health_listener_unavailable") {
		t.Fatal("a taken port was not reported")
	}
	held.Close()
	stop := serveHealth(address, true, true, serving, logger)
	defer stop()
	response, err := http.Get("http://" + address + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if body, _ := io.ReadAll(response.Body); string(body) != "paperboat_reporting_enabled 1\n" {
		t.Fatalf("metrics = %q", body)
	}
}
