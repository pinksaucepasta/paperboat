package errorreport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestCLIErrorLogBecomesOneEventWithoutItsText(t *testing.T) {
	transport := &recordingTransport{}
	reporter := newSignalReporter("https://public@example.invalid/1", "paperboat-test", transport, false, false, 0)
	reference := supportref.New()
	bridge := logging.New(reporter.LogSink("paperboatd", reference), logging.Options{})
	defer bridge.Close()
	logger := slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil)))
	for range 10 {
		logger.Error("upload to https://user:hunter2@files.example.com failed", "error", &fs.PathError{Op: "open", Path: "/home/person/secret", Err: fs.ErrPermission}, "token", "pbt_abc123")
	}
	bridge.Flush(context.Background())
	// One source line sends three events at once.
	if len(transport.events) != 3 {
		t.Fatalf("events=%d", len(transport.events))
	}
	event := transport.events[0]
	for key, want := range map[string]string{"component": "paperboat-daemon", "code": "error_log", "stage": "logging", "cause": "permission_denied", "error_type": "errorString", "error_chain": "PathError,errorString", "support_reference": reference, "source_file": "log_events_test.go"} {
		if event.Tags[key] != want {
			t.Errorf("tag %s=%q want %q", key, event.Tags[key], want)
		}
	}
	if !strings.HasPrefix(event.Message, "log_events_test.go:") || !strings.HasSuffix(event.Message, "TestCLIErrorLogBecomesOneEventWithoutItsText: permission_denied (errorString)") || len(event.Exception) != 1 || event.Exception[0].Type != "error_log" || event.Exception[0].Value != event.Message || len(event.Fingerprint) != 7 || event.Fingerprint[0] != "paperboat-error-log" {
		t.Fatalf("event=%+v", event)
	}
	if got := event.Tags["error_message"]; got != "open /home/<user>/secret: permission denied" {
		t.Errorf("error_message=%q", got)
	}
	encoded, err := json.Marshal(transport.events)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"upload", "hunter2", "files.example.com", "/home/person", "pbt_abc123"} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q", leaked)
		}
	}
}

func TestCLILogBurstNeverCrowdsOutAnExplicitReport(t *testing.T) {
	transport := &recordingTransport{}
	reporter := newSignalReporter("https://public@example.invalid/1", "paperboat-test", transport, false, false, 0)
	sink := reporter.LogSink("paperboatd", supportref.New())
	for line := 1; line <= 100; line++ {
		sink.CaptureLog(reporting.LogEvent{At: time.Now(), SourceFile: "main.go", SourceFunction: "main.serve", SourceLine: line})
	}
	logged := len(transport.events)
	if logged != reporting.LogEventBurst {
		t.Fatalf("log events=%d want %d", logged, reporting.LogEventBurst)
	}
	for _, classification := range []string{"command_failed", "daemon_failed", "update_failed"} {
		reporter.Capture(context.Background(), "paperboat-daemon", classification)
	}
	if explicit := len(transport.events) - logged; explicit != maximumPerMinute {
		t.Fatalf("explicit reports=%d of %d after a burst of log errors", explicit, maximumPerMinute)
	}
}

// A daemon restarted every few seconds, failing at a new place each time, gets no fresh log allowance.
func TestCrashLoopingProcessesShareTheLogLimit(t *testing.T) {
	state := filepath.Join(t.TempDir(), "sentry-flood.json")
	transport := &recordingTransport{}
	for process := range 40 {
		r := newSignalReporter("https://public@example.invalid/1", "paperboat-test", transport, false, false, 0)
		r.PersistFloodState(state)
		r.LogSink("paperboatd", "").CaptureLog(reporting.LogEvent{At: time.Now(), SourceFile: "main.go", SourceFunction: "main.serve", SourceLine: process + 1})
		r.Flush(context.Background())
	}
	// 40 restarts take well under the 12 minutes that would refill one event.
	if len(transport.events) != reporting.LogEventBurst {
		t.Fatalf("%d events from 40 restarts, want %d", len(transport.events), reporting.LogEventBurst)
	}
}

func TestCLIDisabledReporterIgnoresLogRecords(t *testing.T) {
	for _, reporter := range []*Reporter{nil, {}} {
		sink := reporter.LogSink("pb", "")
		if sink.LogReporting() {
			t.Fatal("a disabled reporter asks for log records")
		}
		bridge := logging.New(sink, logging.Options{})
		slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil))).Error("ignored", "error", errors.New("x"))
		bridge.Close()
	}
}
