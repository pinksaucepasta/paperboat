package updated

import (
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// GO-4N: "Paperboat is busy" (activation_pending) is an expected refusal and must project as rejected, not a
// failed control request; a real update failure still reports.
func TestActivationPendingProjectsAsRejection(t *testing.T) {
	busy := fmt.Errorf("Paperboat is busy: %w", &ControlError{Code: "activation_pending", Message: activationPendingMessage, operation: "check"})
	if fault := errorreport.ProjectFault(t.Context(), "paperboat-cli", "update", "command", "command_failed", busy); fault.Outcome != "rejected" {
		t.Fatalf("busy refusal outcome = %q code = %q", fault.Outcome, fault.Code)
	}
	joined := &ControlError{Code: "activation_pending", Message: activationPendingMessage + " open handoff: input/output error", operation: "check"}
	if fault := errorreport.ProjectFault(t.Context(), "paperboat-cli", "update", "command", "command_failed", joined); fault.Outcome != "failed" {
		t.Fatalf("real fault joined onto the busy code outcome = %q", fault.Outcome)
	}
	failed := fmt.Errorf("update: %w", &ControlError{Code: "update_failed", operation: "install"})
	if fault := errorreport.ProjectFault(t.Context(), "paperboat-cli", "update", "command", "command_failed", failed); fault.Outcome != "failed" {
		t.Fatalf("real failure outcome = %q", fault.Outcome)
	}
}
