package commandreport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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

// fakeSentry answers every envelope with status and returns the error events it received.
func fakeSentry(t *testing.T, status int) (dsn string, received func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var events []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scanner := bufio.NewScanner(r.Body)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			var line map[string]any
			if json.Unmarshal(scanner.Bytes(), &line) != nil {
				continue
			}
			mu.Lock()
			if line["tags"] != nil {
				events = append(events, line)
			}
			mu.Unlock()
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return strings.Replace(server.URL, "http://", "http://public@", 1) + "/1", func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return events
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

func TestAnErrorRecordIsOneFilteredEvent(t *testing.T) {
	dsn, received := fakeSentry(t, http.StatusOK)
	output := &lockedBuffer{}
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
	t.Setenv("PAPERBOAT_SENTRY_DSN", dsn)
	t.Setenv("PAPERBOAT_SENTRY_RELEASE", "paperboat-server:test")
	t.Setenv("PAPERBOAT_SENTRY_ENVIRONMENT", "test")
	previous := slog.Default()
	slog.SetDefault(slog.New(logging.Wrap(slog.NewTextHandler(output, nil))))
	defer slog.SetDefault(previous)
	m := FromEnv()
	if !m.LogReporting() {
		t.Fatal("a configured reporter reports nothing")
	}
	stop := logging.Start(m)
	slog.Error("restore of customer-database failed", "error", fs.ErrPermission, "path", "/srv/customer-database")
	stop()
	m.Close()
	events := received()
	if codes := eventCodes(events); len(codes) != 1 || codes[0] != "error_log" {
		t.Fatalf("events=%v", codes)
	}
	encoded, _ := json.Marshal(events)
	for _, leaked := range []string{"customer-database", "restore of"} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q: %s", leaked, encoded)
		}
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

// The reporter's records about its own delivery are never events: sending them is what is failing.
func TestDeliveryFailureRecordsAreNotEvents(t *testing.T) {
	dsn, _ := fakeSentry(t, http.StatusInternalServerError)
	output := &lockedBuffer{}
	m, err := New(Config{Enabled: true, DSN: dsn, Release: "paperboat-server:test", Environment: "test",
		Logger: slog.New(logging.Wrap(slog.NewTextHandler(output, nil)))})
	if err != nil {
		t.Fatal(err)
	}
	sink := &countingSink{}
	stop := logging.Start(sink)
	m.Capture("service_lifecycle", "service_error", "service_failed", errors.New("refused"))
	m.Close()
	logging.Flush(context.Background())
	stop()
	if !strings.Contains(output.String(), "error reports are not delivered") {
		t.Fatalf("no delivery failure was logged: %s", output.String())
	}
	if sink.count != 0 {
		t.Fatalf("%d events about the reporter's own delivery", sink.count)
	}
}

func TestReporterIsDisabledWithoutConfiguration(t *testing.T) {
	for _, enabled := range []string{"", "false", "true"} {
		t.Setenv("PAPERBOAT_SENTRY_ENABLED", enabled)
		t.Setenv("PAPERBOAT_SENTRY_DSN", "")
		m := FromEnv()
		if m.LogReporting() {
			t.Fatalf("enabled=%q without a DSN reports", enabled)
		}
		m.CaptureLog(reporting.LogEvent{SourceLine: 1})
		m.Close()
	}
}
