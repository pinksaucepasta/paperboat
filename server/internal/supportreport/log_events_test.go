package supportreport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// loggedService is an enabled reporter whose events land in the returned transport, with its worker running and
// its own logger and an application logger going through one log bridge.
func loggedService(t *testing.T) (*Service, *sentry.MockTransport, *logging.Bridge, *slog.Logger) {
	t.Helper()
	service, err := New(&memoryStore{}, Config{Enabled: true, DSN: "https://public@example.invalid/1", Release: "test", Environment: "test"})
	if err != nil {
		t.Fatal(err)
	}
	transport := &sentry.MockTransport{}
	options := service.client.Options()
	options.Transport, options.DisableTelemetryBuffer = transport, true
	client, err := sentry.NewClient(options)
	if err != nil {
		t.Fatal(err)
	}
	service.client.Close()
	service.client = client
	bridge := logging.New(service, logging.Options{Classify: []reporting.NodeClassifier{ClassifyLogError}})
	logger := slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil)))
	service.SetLogger(logger)
	t.Cleanup(func() { bridge.Close(); service.Close() })
	return service, transport, bridge, logger
}

// drain runs the reporter's worker until its queue is processed and returns the exception events sent.
func drain(t *testing.T, service *Service, transport *sentry.MockTransport, bridge *logging.Bridge) []*sentry.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bridge.Flush(ctx)
	for len(service.queue) > 0 {
		service.process(ctx, <-service.queue)
	}
	var events []*sentry.Event
	for _, event := range transport.Events() {
		if event.Type == "" && len(event.Exception) > 0 {
			events = append(events, event)
		}
	}
	return events
}

type logSQLError struct{}

func (logSQLError) Error() string    { return "duplicate key person@example.com" }
func (logSQLError) SQLState() string { return "23505" }

func TestServerErrorLogBecomesOneFilteredEvent(t *testing.T) {
	service, transport, bridge, logger := loggedService(t)
	for range 10 {
		logger.Error("break-glass worker", "error", logSQLError{}, "email", "person@example.com")
	}
	events := drain(t, service, transport, bridge)
	if len(events) != 3 {
		t.Fatalf("events=%d want the burst of 3", len(events))
	}
	event := events[0]
	if !strings.HasPrefix(event.Message, "log_events_test.go:") || !strings.HasSuffix(event.Message, "TestServerErrorLogBecomesOneFilteredEvent: postgres_unique_violation (logSQLError)") || event.Tags["code"] != "error_log" || event.Tags["cause"] != "postgres_unique_violation" || event.Tags["component"] != "paperboat-server" || event.Tags["source_file"] != "log_events_test.go" || !ValidReference(event.Tags["support_reference"]) {
		t.Fatalf("event=%+v", event)
	}
	if len(event.Exception) != 1 || event.Exception[0].Type != "error_log" || event.Exception[0].Value != event.Message || len(event.Fingerprint) != 7 || event.Fingerprint[0] != "paperboat-error-log" {
		t.Fatalf("grouping=%+v %v", event.Exception, event.Fingerprint)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if got := event.Tags["error_message"]; got != "duplicate key <email>" {
		t.Errorf("error_message=%q", got)
	}
	for _, leaked := range []string{"person@example.com", "break-glass"} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q", leaked)
		}
	}
}

func TestExplicitServerCaptureAndItsLogRecordAreOneEvent(t *testing.T) {
	service, transport, bridge, logger := loggedService(t)
	ctx := service.Context(context.Background(), NewReference())
	// The two ways a captured fault is logged: the reporter's own LogFault, and a request logger with LogContext.
	fault := service.CaptureFailure(ctx, "paperboat-server", "worker_certificates", "worker_exit", "worker_failed", errors.New("worker stopped"))
	service.LogFault(ctx, slog.LevelError, "background worker failed", fault)
	logger.Log(fault.LogContext(ctx), slog.LevelError, "HTTP operation failed", fault.LogAttrs()...)
	CaptureFromContext(ctx, "paperboat-server", "worker_certificates", "service_error", "service_failed", errors.New("second failure"))
	events := drain(t, service, transport, bridge)
	if len(events) != 2 {
		t.Fatalf("events=%d want one per captured failure", len(events))
	}
	for _, event := range events {
		if event.Tags["code"] == "error_log" {
			t.Fatalf("a captured fault was reported again from its log record: %+v", event.Tags)
		}
	}
}

func TestUncapturedFaultLoggedAtErrorIsReported(t *testing.T) {
	service, transport, bridge, _ := loggedService(t)
	fault := ProjectFault(context.Background(), "paperboat-server", "worker_reporting_storage", "service_error", "support_storage_failed", errors.New("save failed"))
	service.LogFault(context.Background(), slog.LevelError, "support report persistence failed", fault)
	events := drain(t, service, transport, bridge)
	// The event names the line that logged through the reporter, not the reporter's own helper.
	if len(events) != 1 || events[0].Tags["source_file"] != "log_events_test.go" || !strings.HasSuffix(events[0].Tags["source_function"], "TestUncapturedFaultLoggedAtErrorIsReported") {
		t.Fatalf("events=%+v", events)
	}
}

// Without a reporter bound to its context, CaptureFromContext logs through the default logger: each caller's line
// is its own event group and limit.
func TestFaultsLoggedForACallerAreGroupedByItsLine(t *testing.T) {
	service, transport, bridge, logger := loggedService(t)
	previous := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(previous)
	failure := errors.New("save failed")
	CaptureFromContext(context.Background(), "paperboat-server", "worker_certificates", "service_error", "service_failed", failure)
	CaptureFromContext(context.Background(), "paperboat-server", "worker_certificates", "service_error", "service_failed", failure)
	events := drain(t, service, transport, bridge)
	if len(events) != 2 || events[0].Tags["source_file"] != "log_events_test.go" || events[0].Tags["source_line"] == events[1].Tags["source_line"] {
		for _, event := range events {
			t.Log(event.Tags)
		}
		t.Fatalf("events=%d want one per calling line", len(events))
	}
}

func TestServerLogBurstNeverCrowdsOutACapturedFault(t *testing.T) {
	service, transport, bridge, _ := loggedService(t)
	for line := 1; line <= 200; line++ {
		service.CaptureLog(reporting.LogEvent{At: time.Now(), SourceFile: "main.go", SourceFunction: "main.serve", SourceLine: line,
			Projection: reporting.Projection{Cause: "internal", ErrorType: "error"}})
	}
	ctx := service.Context(context.Background(), NewReference())
	service.CaptureFailure(ctx, "paperboat-server", "worker_certificates", "worker_exit", "worker_failed", errors.New("worker stopped"))
	logged, captured := 0, 0
	for _, event := range drain(t, service, transport, bridge) {
		if event.Tags["code"] == "error_log" {
			logged++
		} else {
			captured++
		}
	}
	if logged != reporting.LogEventBurst || captured != 1 {
		t.Fatalf("logged=%d captured=%d, want %d and 1", logged, captured, reporting.LogEventBurst)
	}
}

func TestDisabledServerReporterIgnoresLogRecords(t *testing.T) {
	service, err := New(&memoryStore{}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if service.LogReporting() || (*Service)(nil).LogReporting() {
		t.Fatal("a disabled reporter asks for log records")
	}
	service.CaptureLog(reporting.LogEvent{SourceLine: 1})
}
