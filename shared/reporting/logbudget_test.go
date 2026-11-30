package reporting_test

// What a log event may carry, and what log events may cost. These tests use only the bridge and the reporter's public
// calls.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestFormattedLogMessageNeverLeavesTheProcess(t *testing.T) {
	transport := &bridgeTransport{}
	_, bridge, logger := bridged(t, transport)
	values := []string{"billing-api", "acme-payroll", "marta", "orchid-laptop", "qzkvbnwmtr"}
	logger.Error(fmt.Sprintf("tunnel %s for workspace %s refused for user %s on %s", values[0], values[1], values[2], values[3]))
	logger.Error("rejected "+values[4], values[2], values[3], slog.Group(values[0], "name", values[1]))
	bridge.Flush(context.Background())
	events := transport.all()
	if len(events) != 2 {
		t.Fatalf("events=%d", len(events))
	}
	encoded, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range append(values, "refused for", "rejected ") {
		if strings.Contains(string(encoded), leaked) {
			t.Errorf("exported events carry %q: %s", leaked, encoded)
		}
	}
}

func TestLogBurstNeverCrowdsOutAnExplicitReport(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, _, _ := bridged(t, transport)
	for line := 1; line <= 200; line++ {
		reporter.CaptureLog(reporting.LogEvent{SourceFile: "main.go", SourceFunction: "main.serve", SourceLine: line,
			Projection: reporting.Projection{Cause: "internal", ErrorType: "error"}})
	}
	logged := len(transport.all())
	if logged < 1 || logged > 5 {
		t.Fatalf("%d log events from a burst, want at most 5", logged)
	}
	for _, definition := range []string{"service_run", "service_shutdown", "service_build"} {
		reporter.CaptureFailure(context.Background(), definition, errors.New("failed"))
	}
	explicit := 0
	for _, event := range transport.all() {
		if event.Tags["code"] != "error_log" {
			explicit++
		}
	}
	if explicit != 3 {
		t.Fatalf("%d of 3 explicit reports sent after a burst of log errors", explicit)
	}
}

// failingTransport logs an Error about each event it is given, through the bridged logger, as a transport that
// cannot send would.
type failingTransport struct {
	bridgeTransport
	logger *slog.Logger
}

func (t *failingTransport) SendEvent(event *sentry.Event) {
	t.bridgeTransport.SendEvent(event)
	t.logger.Error("Sentry send failed", "error", errors.New("connection refused"))
}

func TestTransportErrorLogIsNotAnEventAboutItself(t *testing.T) {
	transport := &failingTransport{}
	reporter, err := reporting.NewTestReporter("paperboat-edge", transport)
	if err != nil {
		t.Fatal(err)
	}
	bridge := logging.New(reporter, logging.Options{})
	t.Cleanup(bridge.Close)
	transport.logger = slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, nil)))
	transport.logger.Error("the failure")
	for range 3 {
		bridge.Flush(context.Background())
	}
	if events := transport.all(); len(events) != 1 {
		t.Fatalf("events=%d, want only the failure and none about sending it", len(events))
	}
}
