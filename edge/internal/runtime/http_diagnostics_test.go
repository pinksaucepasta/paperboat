package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestHTTPDiagnosticsPanicAbortAndRecovery(t *testing.T) {
	const reference = "support_10000000-0000-4000-8000-000000000001"
	if os.Getenv("PB_HTTP_DIAGNOSTIC_HELPER") == "1" {
		reporter, err := reporting.New("paperboat-edge")
		if err != nil {
			t.Fatal(err)
		}
		defer reporter.Close()
		ctx := reporting.WithSupportReference(context.Background(), reference)
		var mode atomic.Int32
		handler := httpDiagnosticHandler(ctx, "test", reporter, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch mode.Load() {
			case 0:
				panic("PRIVATE_PANIC_PAYLOAD")
			case 2:
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		server := httptest.NewUnstartedServer(handler)
		server.Config.ErrorLog = httpDiagnosticLogger(ctx, reporter)
		server.Start()
		defer server.Close()
		transport := &http.Transport{}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: time.Minute}
		if response, err := client.Get(server.URL + "/PRIVATE_PATH"); err == nil {
			response.Body.Close()
			t.Fatal("panic produced successful response")
		}
		mode.Store(1)
		response, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatal("HTTP recovery failed")
		}
		mode.Store(2)
		if response, err := client.Get(server.URL); err == nil {
			response.Body.Close()
			t.Fatal("AbortHandler produced successful response")
		}
		server.Config.ErrorLog.Printf("TLS failure from PRIVATE_IP: PRIVATE_CREDENTIAL")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHTTPDiagnosticsPanicAbortAndRecovery$")
	command.Env = append(os.Environ(), "PB_HTTP_DIAGNOSTIC_HELPER=1", "PAPERBOAT_SENTRY_ENABLED=false")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("HTTP diagnostic helper failed: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "PRIVATE_") {
		t.Fatal("HTTP diagnostic leaked private data")
	}
	var faults []reporting.Fault
	aborted := 0
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		// The wrapper's end line of an aborted request (the process's default text log here).
		if strings.Contains(line, " "+httpaccess.Message+" ") {
			if strings.Contains(line, "aborted=true") {
				aborted++
			}
			continue
		}
		var fault reporting.Fault
		if err := json.Unmarshal([]byte(line), &fault); err != nil {
			t.Fatal("invalid HTTP diagnostic")
		}
		faults = append(faults, fault)
	}
	// At least one each: the client retries the aborted GET when the abort lands on a reused connection.
	if aborted < 2 {
		t.Fatalf("end lines of the panic and the abort = %d, want at least 2\n%s", aborted, stderr.String())
	}
	if len(faults) != 2 {
		t.Fatalf("faults=%d, want exactly panic and finite fallback; AbortHandler must be silent", len(faults))
	}
	if faults[0].Code != "process_panic" || faults[0].Cause != "process_panic" || faults[1].Code != "http_server_failed" {
		t.Fatalf("HTTP diagnostics lost classification: %+v", faults)
	}
	for _, fault := range faults {
		if fault.SupportReference != reference || fault.CorrelationID != reference || fault.SourceFile == "" {
			t.Fatal("HTTP diagnostic lost process correlation/source")
		}
	}
}

func TestHTTPDiagnosticWriterIgnoresClientCausedLines(t *testing.T) {
	if os.Getenv("PB_HTTP_DIAGNOSTIC_HELPER") == "2" {
		reporter, err := reporting.New("paperboat-edge")
		if err != nil {
			t.Fatal(err)
		}
		defer reporter.Close()
		logger := httpDiagnosticLogger(context.Background(), reporter)
		logger.Printf("http: TLS handshake error from PRIVATE_IP: client sent an HTTP request to an HTTPS server")
		logger.Printf("http2: server: error reading preface from client PRIVATE_IP: unexpected EOF")
		logger.Printf("http: Accept error: too many open files; retrying in 5ms")
		logger.Printf("http: panic serving PRIVATE_IP: PRIVATE_PANIC")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHTTPDiagnosticWriterIgnoresClientCausedLines$")
	command.Env = append(os.Environ(), "PB_HTTP_DIAGNOSTIC_HELPER=2", "PAPERBOAT_SENTRY_ENABLED=false")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("helper failed: %v\n%s", err, stderr.String())
	}
	if got := strings.Count(stderr.String(), `"http_server_failed"`); got != 2 {
		t.Fatalf("http_server_failed events=%d, want 2 (Accept error, panic only):\n%s", got, stderr.String())
	}
	if strings.Contains(stderr.String(), "PRIVATE_") {
		t.Fatal("diagnostic leaked private data")
	}
}
