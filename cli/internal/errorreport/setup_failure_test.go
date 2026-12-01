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
	r := newReporter("https://public@example.invalid/1", "test", transport)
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
