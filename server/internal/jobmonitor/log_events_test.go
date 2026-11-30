package jobmonitor

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// fakeSentry answers every envelope with status and returns the error events and check-ins it received.
func fakeSentry(t *testing.T, status int) (dsn string, received func() (events, checkIns []map[string]any)) {
	t.Helper()
	var mu sync.Mutex
	var events, checkIns []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scanner := bufio.NewScanner(r.Body)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			var line map[string]any
			if json.Unmarshal(scanner.Bytes(), &line) != nil {
				continue
			}
			mu.Lock()
			if line["monitor_slug"] != nil {
				checkIns = append(checkIns, line)
			} else if line["tags"] != nil {
				events = append(events, line)
			}
			mu.Unlock()
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return strings.Replace(server.URL, "http://", "http://public@", 1) + "/1", func() ([]map[string]any, []map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		return events, checkIns
	}
}

func eventCodes(events []map[string]any) (codes []string) {
	for _, event := range events {
		tags, _ := event["tags"].(map[string]any)
		code, _ := tags["code"].(string)
		codes = append(codes, code)
	}
	return codes
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestLogsOnlyMonitorSendsAnErrorRecordAsOneFilteredEvent(t *testing.T) {
	dsn, received := fakeSentry(t, http.StatusOK)
	output := &lockedBuffer{}
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
	t.Setenv("PAPERBOAT_SENTRY_DSN", dsn)
	t.Setenv("PAPERBOAT_SENTRY_RELEASE", "paperboat-server:test")
	t.Setenv("PAPERBOAT_SENTRY_ENVIRONMENT", "test")
	previous := slog.Default()
	slog.SetDefault(slog.New(logging.Wrap(slog.NewTextHandler(output, nil))))
	defer slog.SetDefault(previous)
	m := LogsFromEnv()
	if !m.LogReporting() {
		t.Fatal("a configured logs-only monitor reports nothing")
	}
	stop := logging.Start(m)
	m.Start()(false)
	slog.Error("restore of customer-database failed", "error", fs.ErrPermission, "path", "/srv/customer-database")
	// With no monitor of its own, a command's final failure is its log record.
	var none *Monitor
	none.CaptureFailureAt("backup_cleanup", "unsafe_storage", fs.ErrPermission)
	stop()
	m.Close()
	events, checkIns := received()
	if codes := eventCodes(events); len(codes) != 2 || codes[0] != "error_log" || codes[1] != "error_log" || len(checkIns) != 0 {
		t.Fatalf("events=%v check-ins=%d", codes, len(checkIns))
	}
	encoded, _ := json.Marshal(events)
	for _, leaked := range []string{"customer-database", "restore of"} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q: %s", leaked, encoded)
		}
	}
	if strings.Contains(output.String(), "shutdown complete") {
		t.Errorf("a logs-only monitor printed a job monitor shutdown line: %s", output.String())
	}
}

func TestCapturedBackupFailureIsOneEvent(t *testing.T) {
	dsn, received := fakeSentry(t, http.StatusOK)
	m, err := New(Config{Enabled: true, DSN: dsn, Release: "paperboat-server:test", Environment: "test", Slug: "pb-test-backup",
		Logger: slog.New(logging.Wrap(slog.NewTextHandler(io.Discard, nil)))})
	if err != nil {
		t.Fatal(err)
	}
	stop := logging.Start(m)
	m.CaptureFailureAt("backup_execution", "backup_failed", fs.ErrPermission)
	stop()
	m.Close()
	events, _ := received()
	if codes := eventCodes(events); len(codes) != 1 || codes[0] == "error_log" {
		t.Fatalf("events=%v, want only the captured failure", codes)
	}
}

type countingSink struct {
	mu    sync.Mutex
	count int
}

func (*countingSink) LogReporting() bool { return true }
func (s *countingSink) CaptureLog(reporting.LogEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
}

// The monitor's records about its own delivery are never events: sending them is what is failing.
func TestDeliveryFailureRecordsAreNotEvents(t *testing.T) {
	dsn, _ := fakeSentry(t, http.StatusInternalServerError)
	output := &lockedBuffer{}
	m, err := New(Config{Enabled: true, DSN: dsn, Release: "paperboat-server:test", Environment: "test", Slug: "pb-test-backup",
		Logger: slog.New(logging.Wrap(slog.NewTextHandler(output, nil)))})
	if err != nil {
		t.Fatal(err)
	}
	sink := &countingSink{}
	stop := logging.Start(sink)
	m.Start()(false)
	m.logDeliveryFailure(context.DeadlineExceeded)
	m.Close()
	logging.Flush(context.Background())
	stop()
	if !strings.Contains(output.String(), "Sentry job monitor delivery failed") {
		t.Fatalf("no delivery failure was logged: %s", output.String())
	}
	if sink.count != 0 {
		t.Fatalf("%d events about the monitor's own delivery", sink.count)
	}
}

func TestLogsOnlyMonitorIsDisabledWithoutConfiguration(t *testing.T) {
	for _, enabled := range []string{"", "false", "true"} {
		t.Setenv("PAPERBOAT_SENTRY_ENABLED", enabled)
		t.Setenv("PAPERBOAT_SENTRY_DSN", "")
		m := LogsFromEnv()
		if m.LogReporting() {
			t.Fatalf("enabled=%q without a DSN reports", enabled)
		}
		m.CaptureLog(reporting.LogEvent{SourceLine: 1})
		m.Close()
	}
}
