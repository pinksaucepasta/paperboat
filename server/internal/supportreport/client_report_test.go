package supportreport

import (
	"errors"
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
		event.Tags["code"] != r.Code || event.Tags["error_chain"] != "OpError,Errno" || event.Tags["source_file"] != r.SourceFile || event.Exception[0].Type != "OpError" {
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
