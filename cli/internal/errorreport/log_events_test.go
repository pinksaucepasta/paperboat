package errorreport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestCLIErrorLogBecomesOneEventWithoutItsText(t *testing.T) {
	transport := &recordingTransport{}
	reporter := newReporter("https://public@example.invalid/1", "paperboat-test", transport)
	reference := supportref.New()
	bridge := logging.New(reporter.LogSink("paperboatd", reference), logging.Options{})
	defer bridge.Close()
	logger := slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil)))
	for range 10 {
		logger.Error("upload to https://user:hunter2@files.example.com failed", "error", &fs.PathError{Op: "open", Path: "/home/person/secret", Err: fs.ErrPermission}, "token", "pbt_abc123")
	}
	bridge.Flush(context.Background())
	// The reporter admits three events a minute and three of one fault at once.
	if len(transport.events) != 3 {
		t.Fatalf("events=%d", len(transport.events))
	}
	event := transport.events[0]
	for key, want := range map[string]string{"component": "paperboat-daemon", "code": "error_log", "stage": "logging", "cause": "permission_denied", "error_type": "errorString", "error_chain": "PathError,errorString", "support_reference": reference, "source_file": "log_events_test.go"} {
		if event.Tags[key] != want {
			t.Errorf("tag %s=%q want %q", key, event.Tags[key], want)
		}
	}
	if event.Message != "" || len(event.Exception) != 1 || event.Exception[0].Type != "error_log" || len(event.Fingerprint) != 7 {
		t.Fatalf("event=%+v", event)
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
