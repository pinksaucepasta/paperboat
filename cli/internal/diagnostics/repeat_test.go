package diagnostics

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// X-41: the same failure from the same call site is recorded once per window, whatever its support reference.
func TestRepeatedFailureFromOneCallSiteIsRecordedOncePerWindow(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	recorder := NewMemoryRecorder()
	recorder.clock = func() time.Time { return now }
	fields := func(site string) map[string]string {
		return map[string]string{"component": "paperboat-daemon", "operation": "engine_tunnels", "cause": "permission_denied", "source_function": site}
	}
	references := []string{"support_87bcdf65-acb6-41d1-af28-28dd0b23a78f", "support_3b36870e-733f-4cba-b5e9-a99af850613b"}
	for i := range 10 {
		if err := recorder.RecordWithSupportReference("control_request", "control_request_failed", "warning", references[i%2], fields("a.refresh")); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(recorder.Recent()); got != 1 {
		t.Fatalf("records after ten repeats = %d", got)
	}
	if err := recorder.Record("control_request", "control_request_failed", "warning", fields("b.refresh")); err != nil {
		t.Fatal(err)
	}
	if got := len(recorder.Recent()); got != 2 {
		t.Fatalf("another call site's failure was suppressed: %d records", got)
	}
	now = now.Add(repeatWindow)
	if err := recorder.Record("control_request", "control_request_failed", "warning", fields("a.refresh")); err != nil {
		t.Fatal(err)
	}
	if got := len(recorder.Recent()); got != 3 {
		t.Fatalf("the failure was not recorded again after the window: %d records", got)
	}
	// a record that names no call site (a one-off event) is never held back
	for range 3 {
		if err := recorder.Record("shutdown", "telemetry_shutdown", "info", map[string]string{"component": "paperboat-daemon", "operation": "component_shutdown", "state": "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(recorder.Recent()); got != 6 {
		t.Fatalf("records without a call site were suppressed: %d records", got)
	}
}

// A refused terminal left only "errorString" in the diagnostics, so its cause could not be read from them.
func TestAFaultKeepsTheErrorsOwnWords(t *testing.T) {
	recorder := NewMemoryRecorder()
	fault := errorreport.ProjectFault(t.Context(), "paperboat-daemon", "sessions", "command", "terminal_session_failed",
		fmt.Errorf("terminal owner unavailable: %w", errors.New(`catalog changed for "PRIVATE"`)))
	if err := recorder.RecordFault(fault); err != nil {
		t.Fatal(err)
	}
	text := recorder.Recent()[0].Fields["error_message"]
	if !strings.Contains(text, "terminal owner unavailable: catalog changed") || strings.Contains(text, "PRIVATE") {
		t.Fatalf("error_message = %q", text)
	}
	if _, err := NewEvent(time.Now(), "terminal", "failed", "error", map[string]string{"error_message": `for "PRIVATE"`}); err == nil {
		t.Fatal("an event took an error text that was not reduced")
	}
}
