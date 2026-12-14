package errorreport

import (
	"context"
	"testing"
)

type rejectedHTTP struct{}

func (rejectedHTTP) Error() string         { return "request refused" }
func (rejectedHTTP) DiagnosticStatus() int { return 409 }

// 2026.12.01.1 macOS: a sign-in/pairing failure classified as a refusal printed a support reference but sent no
// exception, so GlitchTip had nothing for it. CaptureSetupFailure sends it; CaptureFailure still drops refusals.
func TestCaptureSetupFailureSendsRefusalsWithReference(t *testing.T) {
	transport := &recordingTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, false, false, 0)
	defer r.Flush(context.Background())
	plain := r.CaptureFailure(context.Background(), "pb", "login", "command", "command_failed", rejectedHTTP{})
	if plain.Outcome != "rejected" || len(transport.events) != 0 {
		t.Fatalf("precondition: refusal outcome %q, events %d", plain.Outcome, len(transport.events))
	}
	setup := r.CaptureSetupFailure(context.Background(), "pb", "login", "command", "command_failed", rejectedHTTP{})
	if setup.Outcome != "failed" || len(transport.events) != 1 {
		t.Fatalf("setup failure outcome %q, events %d", setup.Outcome, len(transport.events))
	}
	if got := transport.events[0].Tags["support_reference"]; got != setup.SupportReference || got == "" {
		t.Fatalf("event reference %q, want %q", got, setup.SupportReference)
	}
}

type stuckProbe struct{ probe string }

func (e stuckProbe) Error() string                    { return "host service did not become ready" }
func (e stuckProbe) DiagnosticReadinessProbe() string { return e.probe }

// The readiness probe that never came up reaches GlitchTip as a validated tag, through the reporter's real
// sanitizer; anything outside the vocabulary is dropped.
func TestReadinessProbeTagSurvivesTheSanitizer(t *testing.T) {
	transport := &recordingTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, false, false, 0)
	defer r.Flush(context.Background())
	r.CaptureSetupFailure(context.Background(), "pb", "login", "command", "command_failed", stuckProbe{"system_service_scope"})
	r.CaptureSetupFailure(context.Background(), "pb", "pair", "command", "command_failed", stuckProbe{"/Users/alice secret"})
	if len(transport.events) != 2 {
		t.Fatalf("events = %d", len(transport.events))
	}
	if got := transport.events[0].Tags["readiness_probe"]; got != "system_service_scope" {
		t.Fatalf("readiness_probe = %q", got)
	}
	if got, ok := transport.events[1].Tags["readiness_probe"]; ok {
		t.Fatalf("unknown probe leaked as %q", got)
	}
}
