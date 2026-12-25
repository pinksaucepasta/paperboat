package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	servepkg "github.com/pinksaucepasta/paperboat/cli/internal/serve"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type retainingHandler struct {
	fields []map[string]string
}

func (h *retainingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *retainingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *retainingHandler) WithGroup(string) slog.Handler            { return h }
func (h *retainingHandler) Handle(_ context.Context, record slog.Record) error {
	fields := map[string]string{}
	if retainHTTPEnd(record, fields) {
		h.fields = append(h.fields, fields)
	}
	return nil
}

// A local server's 5xx keeps its server, status, code and duration in the daemon's diagnostics; its path never does.
// A record that only borrows the message is not retained.
func TestLocalServerEndLineKeepsItsLabels(t *testing.T) {
	retained := &retainingHandler{}
	logger := slog.New(retained)
	handler := httpaccess.Wrap(httpaccess.Options{Server: "local_api", FailuresOnly: true, Logger: logger}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(httpaccess.ErrorCodeHeader, "runtime_unavailable")
		w.WriteHeader(http.StatusBadGateway)
	}))
	// The daemon's local servers share one line a second, which another test may have used.
	for deadline := time.Now().Add(3 * time.Second); len(retained.fields) == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/private-name", nil))
	}
	logger.Warn(httpaccess.Message, "server", "forged")
	if len(retained.fields) != 1 {
		t.Fatalf("retained %v", retained.fields)
	}
	fields := retained.fields[0]
	if fields["stage"] != "local_api" || fields["http_status"] != "502" || fields["reason"] != "runtime_unavailable" || fields["duration_ms"] == "" {
		t.Fatalf("fields %v", fields)
	}
	for _, value := range fields {
		if strings.Contains(value, "private-name") {
			t.Fatalf("path retained: %v", fields)
		}
	}
}

// What `pb serve` and `pb tunnel <port>` serve from: the server's end lines and net/http's own complaints go to the local
// diagnostics record, and nothing reaches the terminal the user is serving from.
func TestLocalServeLogsToDiagnosticsNeverTheTerminal(t *testing.T) {
	recorder := diagnostics.NewMemoryRecorder()
	defer recorder.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	terminal := make(chan []byte, 1)
	go func() { data, _ := io.ReadAll(reader); terminal <- data }()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = writer, writer
	restored := false
	restoreLogger := configureProcessLogging([]string{"serve"}, recorder, supportref.New(), nil)
	restore := func() {
		if !restored {
			restored = true
			restoreLogger()
			os.Stdout, os.Stderr = stdout, stderr
			_ = writer.Close()
		}
	}
	defer restore()
	server, err := servepkg.Start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/private-panic":
			panic("private-panic-value")
		case "/private-broken":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
	get := func(path string) {
		if response, err := client.Get("http://127.0.0.1:" + strconv.Itoa(int(server.Port())) + path); err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}
	ends := func() (found []diagnostics.Event) {
		for _, event := range recorder.Recent() {
			if event.Category == "local_http" {
				found = append(found, event)
			}
		}
		return found
	}
	get("/private-file")
	get("/private-panic")
	for deadline := time.Now().Add(5 * time.Second); len(ends()) == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		get("/private-broken")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	restore()
	if written := <-terminal; len(written) != 0 {
		t.Fatalf("terminal output: %q", written)
	}
	found := ends()
	if len(found) == 0 || found[0].Fields["stage"] != "local_serve" || found[0].Fields["http_status"] != "500" {
		t.Fatalf("diagnostics: %+v", found)
	}
	for _, event := range recorder.Recent() {
		for _, value := range event.Fields {
			if strings.Contains(value, "private-") {
				t.Fatalf("a path or panic value was retained: %+v", event)
			}
		}
	}
}
