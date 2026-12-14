package reporting_test

// End to end: a log record through shared/logging and the real reporter to the SDK transport.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type bridgeTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
	// block, when not nil, stalls every send until it is closed.
	block chan struct{}
}

func (*bridgeTransport) Configure(sentry.ClientOptions) {}
func (t *bridgeTransport) SendEvent(event *sentry.Event) {
	if t.block != nil {
		<-t.block
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, event)
}
func (*bridgeTransport) Flush(time.Duration) bool              { return true }
func (*bridgeTransport) FlushWithContext(context.Context) bool { return true }
func (*bridgeTransport) Close()                                {}
func (t *bridgeTransport) all() []*sentry.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*sentry.Event(nil), t.events...)
}

func bridged(t *testing.T, transport *bridgeTransport) (*reporting.Reporter, *logging.Bridge, *slog.Logger) {
	t.Helper()
	reporter, err := reporting.NewTestReporter("paperboat-edge", transport)
	if err != nil {
		t.Fatal(err)
	}
	bridge := logging.New(reporter, logging.Options{})
	t.Cleanup(bridge.Close)
	return reporter, bridge, slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, nil)))
}

func TestErrorLogReachesTheReporterAsOneFilteredEvent(t *testing.T) {
	transport := &bridgeTransport{}
	_, bridge, logger := bridged(t, transport)
	reference := reporting.Reference()
	ctx := reporting.WithSupportReference(context.Background(), reference)
	const secret = "person@example.com"
	for range 10 {
		logger.ErrorContext(ctx, "usage upload failed for "+secret, "error", errors.New("Bearer abc123 "+secret), "cookie", "session=abc123", "dsn", "https://abc123@glitchtip.example.com/1")
	}
	bridge.Flush(context.Background())
	events := transport.all()
	if len(events) != 3 {
		t.Fatalf("events=%d want the burst of 3", len(events))
	}
	event := events[0]
	title := regexp.MustCompile(`^logbridge_test\.go:\d+ reporting_test\.TestErrorLogReachesTheReporterAsOneFilteredEvent: internal \(errorString\)$`)
	if !title.MatchString(event.Message) || event.Level != sentry.LevelError || event.Release != "release" {
		t.Fatalf("event=%+v", event)
	}
	for key, want := range map[string]string{"component": "paperboat-edge", "code": "error_log", "stage": "log", "name": "edge_error_log", "error_type": "errorString", "support_reference": reference, "source_file": "logbridge_test.go"} {
		if event.Tags[key] != want {
			t.Errorf("tag %s=%q want %q", key, event.Tags[key], want)
		}
	}
	if len(event.Exception) != 1 || event.Exception[0].Type != "error_log" || event.Exception[0].Value != event.Message {
		t.Fatalf("exception=%+v", event.Exception)
	}
	want := []string{"paperboat-error-log", "paperboat-edge", "logbridge_test.go", event.Tags["source_function"], event.Tags["source_line"], "internal", "errorString"}
	if !slices.Equal(event.Fingerprint, want) {
		t.Fatalf("fingerprint=%v", event.Fingerprint)
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if got := event.Tags["error_message"]; got != "Bearer <redacted> <email>" {
		t.Errorf("error_message=%q", got)
	}
	for _, leaked := range []string{secret, "usage upload", "abc123", "glitchtip", "session="} {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q", leaked)
		}
	}
}

func TestOptedInWarningIsAWarningEvent(t *testing.T) {
	transport := &bridgeTransport{}
	_, bridge, logger := bridged(t, transport)
	logger.Warn("certificate renewal is late", slog.Bool("report_error", true))
	bridge.Flush(context.Background())
	if events := transport.all(); len(events) != 1 || events[0].Level != sentry.LevelWarning {
		t.Fatalf("events=%+v", events)
	}
}

func TestExplicitCaptureThenMarkedLogIsOneEvent(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, bridge, logger := bridged(t, transport)
	ctx := context.Background()
	failure := errors.New("listener failed")
	reporter.CaptureFailure(ctx, "service_run", failure)
	logger.ErrorContext(reporting.MarkReported(ctx), "service failed", "error", failure)
	bridge.Flush(ctx)
	events := transport.all()
	if len(events) != 1 || events[0].Tags["code"] != "service_failed" {
		t.Fatalf("events=%d %+v", len(events), events)
	}
}

func TestDisabledReporterSendsNothing(t *testing.T) {
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "false")
	reporter, err := reporting.New("paperboat-relay")
	if err != nil {
		t.Fatal(err)
	}
	if reporter.LogReporting() {
		t.Fatal("a disabled reporter asks for log records")
	}
	reporter.CaptureLog(reporting.LogEvent{SourceLine: 1})
}

func TestClosedReporterStopsTakingRecords(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, bridge, logger := bridged(t, transport)
	reporter.Close()
	logger.Error("after the reporter closed")
	bridge.Flush(context.Background())
	if reporter.LogReporting() || len(transport.all()) != 0 {
		t.Fatalf("events=%d", len(transport.all()))
	}
}

func TestStalledTransportNeverBlocksLogging(t *testing.T) {
	transport := &bridgeTransport{block: make(chan struct{})}
	_, bridge, logger := bridged(t, transport)
	defer close(transport.block)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20_000 {
			logger.Error("transport is stalled")
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("logging blocked on a stalled transport")
	}
	if bridge.Dropped() == 0 {
		t.Fatal("nothing counted as dropped")
	}
}
