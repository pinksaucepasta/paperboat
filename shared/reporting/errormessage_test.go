package reporting_test

// Every report names its cause in the program's own words, with the values taken out.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestFailureReportNamesTheWrappedCause(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, bridge, logger := bridged(t, transport)
	failure := fmt.Errorf("sync durable: %w", errors.New("lease conflict"))
	// An observed failure (the local record and the Sentry log), a captured one and a logged one.
	observed, err := json.Marshal(reporter.ObserveFailure(context.Background(), "carrier_handler", failure))
	if err != nil || !strings.Contains(string(observed), "sync durable: lease conflict") {
		t.Errorf("observed failure does not name its cause: %s %v", observed, err)
	}
	reporter.CaptureFailure(context.Background(), "service_run", failure)
	logger.Error("carrier handler failed", "error", failure)
	bridge.Flush(context.Background())
	events := transport.all()
	if len(events) != 2 {
		t.Fatalf("events=%d", len(events))
	}
	for _, event := range events {
		if got := event.Tags["error_message"]; got != "sync durable: lease conflict" {
			t.Errorf("%s event error_message=%q", event.Tags["code"], got)
		}
	}
}

func TestFailureReportRedactsValuesInTheCause(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, bridge, logger := bridged(t, transport)
	failure := fmt.Errorf("read /home/marta/.paperboat/credential with token pbt_9f8e7d6c5b4a for dana@example.com on orchid-laptop: %w",
		errors.New("dial tcp 203.0.113.7:443: connection refused"))
	const want = "read /home/<user>/.paperboat/credential with token <id> for <email> on <redacted>: dial tcp 203.0.113.7:443: connection refused"
	observed := reporter.ObserveFailure(context.Background(), "control_request", failure)
	encodedObserved, _ := json.Marshal(observed)
	reporter.CaptureFailure(context.Background(), "service_run", failure)
	logger.Error("carrier handler failed", "error", failure)
	bridge.Flush(context.Background())
	events := transport.all()
	if len(events) != 2 {
		t.Fatalf("events=%d", len(events))
	}
	for _, event := range events {
		if got := event.Tags["error_message"]; got != want {
			t.Errorf("%s event error_message=%q want %q", event.Tags["code"], got, want)
		}
	}
	encoded, _ := json.Marshal(events)
	for _, leaked := range []string{"marta", "dana", "example.com", "orchid", "pbt_", "9f8e7d6c"} {
		if strings.Contains(string(encoded)+string(encodedObserved), leaked) {
			t.Errorf("a report carries %q", leaked)
		}
	}
}

// A wrapper that prints only its own words does not hide the cause it wraps.
func TestFailureReportNamesACauseTheWrapperLeavesOut(t *testing.T) {
	reporter, _, _ := bridged(t, &bridgeTransport{})
	failure := fmt.Errorf("serve: %w", silentWrapper{fmt.Errorf("sync durable: %w", errors.New("lease conflict"))})
	observed := reporter.ObserveFailure(context.Background(), "carrier_handler", failure)
	encoded, err := json.Marshal(observed)
	if err != nil || !strings.Contains(string(encoded), "serve: HTTP response failed: sync durable: lease conflict") {
		t.Errorf("cause lost: %s %v", encoded, err)
	}
}

type silentWrapper struct{ cause error }

func (silentWrapper) Error() string   { return "HTTP response failed" }
func (w silentWrapper) Unwrap() error { return w.cause }

// The export filter applies the same reduction to whatever reaches it.
func TestExportFilterRedactsAnUnreducedCause(t *testing.T) {
	transport := &bridgeTransport{}
	reporter, _, _ := bridged(t, transport)
	reporter.CaptureLog(reporting.LogEvent{SourceFile: "main.go", SourceFunction: "main.serve", SourceLine: 7,
		ErrorMessage: "lookup db.customer.example.com for marta: no such host"})
	events := transport.all()
	if len(events) != 1 || events[0].Tags["error_message"] != "lookup <host> for <redacted>: no such host" {
		t.Fatalf("events=%+v", events)
	}
}
