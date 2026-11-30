package runtime

// This file uses only what an HTTP client and the edge's server API see, so it also compiles against an edge without
// the access wrapper, where the unreported 5xx is the failing case.

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// captureStderr returns what write put on the process's standard error: the reporter's local faults.
func captureStderr(t *testing.T, write func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = writer
	done := make(chan []byte, 1)
	go func() { data, _ := io.ReadAll(reader); done <- data }()
	defer func() { os.Stderr = previous }()
	write()
	_ = writer.Close()
	return string(<-done)
}

// Every 5xx an edge server answers is reported exactly once: by the edge when its handler reported nothing, and not
// again when the handler did. A 4xx is not a fault.
func TestEdgeHTTPServerReportsEachServerErrorOnce(t *testing.T) {
	for name, test := range map[string]struct {
		status   int
		reported bool
		faults   int
	}{
		"5xx nothing reported":     {status: http.StatusBadGateway, faults: 1},
		"5xx its handler reported": {status: http.StatusBadGateway, reported: true, faults: 1},
		"4xx":                      {status: http.StatusNotFound, faults: 0},
		"success":                  {status: http.StatusOK, faults: 0},
	} {
		reporter, err := reporting.NewOrDisabled("paperboat-edge")
		if err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server, err := NewHTTPServer(HTTPServerSpec{Reporter: reporter, Address: "127.0.0.1:19000", ReadHeaderTimeout: time.Second, IdleTimeout: time.Second, MaxHeaderBytes: 4096,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.reported {
					reporter.ObserveFailure(r.Context(), "control_request", io.ErrUnexpectedEOF)
				}
				w.WriteHeader(test.status)
			})})
		if err != nil {
			t.Fatal(err)
		}
		server.listen = func(string, string) (net.Listener, error) { return listener, nil }
		stderr := captureStderr(t, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := server.Start(ctx); err != nil {
				t.Fatal(err)
			}
			response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}).Get("http://" + listener.Addr().String() + "/")
			if err != nil {
				t.Fatal(err)
			}
			_ = response.Body.Close()
			if response.StatusCode != test.status {
				t.Fatalf("%s: status %d", name, response.StatusCode)
			}
			// Shutdown waits for the handler and what follows it.
			if err := server.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		})
		reporter.Close()
		if got := strings.Count(stderr, `"schema"`); got != test.faults {
			t.Errorf("%s: %d fault reports, want %d: %q", name, got, test.faults, stderr)
		}
	}
}
