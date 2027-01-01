package supportreport

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
)

func clientReportFor(operation string) clientreport.Report {
	return clientreport.Report{SupportReference: NewReference(), Component: clientreport.CLI, Release: "paperboat:2026.12.26.0", Operation: operation, Stage: "peer_connect",
		Code: "transport_failed", Cause: "connection_refused", ErrorType: "OpError", ErrorChain: []string{"OpError", "Errno"}, SourceFile: "cli/internal/api/client.go", SourceFunction: "Client.Do", SourceLine: 7}
}

// A client's failure reaches the owner's own tracker with the client's name, version and words, and one that is not a
// valid report does not.
func TestClientFailureAsATrackerEvent(t *testing.T) {
	r := clientReportFor("connect")
	fault := Fault{SupportReference: r.SupportReference, Component: r.Component, Operation: r.Operation, Stage: r.Stage, Code: r.Code, Cause: r.Cause, ErrorType: r.ErrorType,
		ErrorChain: r.ErrorChain, SourceFile: r.SourceFile, SourceFunction: r.SourceFunction, SourceLine: r.SourceLine, Outcome: "failed", Severity: "error"}
	event := NewFaultEvent(fault, nil)
	if event == nil {
		t.Fatal("no event")
	}
	event.Release = r.Release
	event = sanitize(event) // the client's filter, on the way out
	if event == nil || event.Release != r.Release || event.Level != sentry.LevelError || event.Tags["component"] != r.Component || event.Tags["operation"] != "connect" ||
		event.Tags["code"] != r.Code || event.Tags["error_chain"] != "OpError,Errno" || event.Tags["source_file"] != r.SourceFile || event.Exception[0].Type != r.Code || event.Sdk.Name == "" {
		t.Fatalf("event %+v", event)
	}
	event.Tags["code"] = "ada_failed"
	if sanitize(event) != nil {
		t.Fatal("an event with an unknown code passed")
	}
}

// Many failing clients have a budget of their own, so the server's own failures are still recorded.
func TestClientReportsHaveTheirOwnBudget(t *testing.T) {
	store := &memoryStore{}
	s, err := New(store, Config{})
	if err != nil {
		t.Fatal(err)
	}
	s.clients.Take(time.Now().UTC(), maxClientReportsPerMinute, maxClientReportsPerMinute)
	s.CaptureClient(t.Context(), "user_a", clientReportFor("connect"))
	if len(s.queue) != 0 {
		t.Fatal("a client's report passed the budget")
	}
	s.CaptureFailure(t.Context(), "paperboat-server", "service_lifecycle", "service_error", "service_failed", errors.New("x"))
	if len(s.queue) != 1 {
		t.Fatalf("%d of the server's own failures are queued, want 1", len(s.queue))
	}
}

// A node's logged failure says in its title where it happened, not only "errorString: internal".
func TestNodeLogEventIsNamedByItsSource(t *testing.T) {
	e := &sentry.Event{Tags: map[string]string{"support_reference": NewReference(), "component": "paperboat-edge", "operation": "service_lifecycle", "stage": "log",
		"code": "error_log", "cause": "internal", "error_type": "errorString", "source_file": "edge/internal/edgehttp/telemetry.go",
		"source_function": "requestLifecycle.reportFailure", "source_line": "582"}}
	out := sanitize(e)
	if out == nil || len(out.Exception) != 1 || !strings.Contains(out.Exception[0].Value, "requestLifecycle.reportFailure") {
		t.Fatalf("event %+v", out)
	}
}

// Two Go errors that failed at the same place for the same reason are two issues.
func TestTheErrorTypeIsPartOfTheGroup(t *testing.T) {
	for component, operation := range map[string]string{"paperboat-server": "service_lifecycle", "paperboat-edge": "service_lifecycle"} {
		groups := map[string]bool{}
		for _, errorType := range []string{"errorString", "joinError"} {
			out := sanitize(&sentry.Event{Tags: map[string]string{"support_reference": NewReference(), "component": component, "operation": operation, "stage": "startup",
				"code": "service_failed", "cause": "internal", "error_type": errorType, "outcome": "failed", "severity": "error"}})
			if out == nil {
				t.Fatalf("%s: no event", component)
			}
			groups[strings.Join(out.Fingerprint, "/")] = true
		}
		if len(groups) != 2 {
			t.Fatalf("%s groups: %v", component, groups)
		}
	}
}
