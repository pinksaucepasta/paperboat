//go:build linux || darwin

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

// F14-02: an update refused because SSH connections are open says how many and that --force ends
// them, in text and in JSON, and it is a retryable refusal that changed nothing.
func TestUpdateRefusedForOpenConnectionsNamesThemAndForce(t *testing.T) {
	refusal := &updated.ControlError{Code: "active_terminal_sessions", Message: "Paperboat is busy: 2 open SSH connections. Wait, close them, or use --force."}
	err := updateControlFailure("install approved update", refusal)
	failure := classifyCommandFailure(err)
	if failure.kind != commandRejected || commandFailureMessage(err, failure) != refusal.Message {
		t.Fatalf("kind=%v message=%q", failure.kind, commandFailureMessage(err, failure))
	}
	result := classifyCLIJSONError(err)
	if result.StateChanged != false || !result.Retryable || result.Message != refusal.Message || !strings.Contains(result.Recovery, "--force") {
		t.Fatalf("json = %+v", result)
	}
	// Terminal sessions keep their own, older wording.
	terminal := updateControlFailure("install approved update", &updated.ControlError{Code: "active_terminal_sessions", Message: "update is waiting for running or detached terminal sessions to finish"})
	if strings.Contains(commandFailureMessage(terminal, classifyCommandFailure(terminal)), "open SSH") {
		t.Fatal("terminal-session refusal gained ssh wording")
	}
}

// F14-03: an update that cannot be staged because the disk is full says so and that nothing changed,
// instead of telling the user to approve administrator access.
func TestUpdateOnAFullDiskNamesTheDiskAndNothingChanged(t *testing.T) {
	err := fmt.Errorf("install: %w", hostinstall.ErrInsufficientSpace)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "not enough free disk space") || !strings.Contains(message, "Nothing was changed") || strings.Contains(message, "administrator") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "insufficient_disk_space" || result.StateChanged != false || result.Retryable || !strings.Contains(result.Recovery, "Free disk space") {
		t.Fatalf("json = %+v", result)
	}
}

// F14-03: an update whose new version's daemon cannot start is rolled back and says so plainly.
func TestUpdateWhoseDaemonCannotStartIsReportedAsRolledBack(t *testing.T) {
	err := fmt.Errorf("install: %w", hostinstall.ErrUpdateNotReady)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "previous version was restored") || !strings.Contains(message, "nothing was changed") || strings.Contains(message, "administrator") || strings.Contains(message, "printed above") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "update_rolled_back" || result.StateChanged != false || !result.Retryable {
		t.Fatalf("json = %+v", result)
	}
}

// A rolled-back update names the step that failed in its message and its JSON error: with --json nothing is printed above it.
func TestRolledBackUpdateCarriesItsFailedStep(t *testing.T) {
	const step = "authentication: This session cannot read the operating system's credential store"
	err := fmt.Errorf("install: %w", &hostinstall.UpdateNotReadyError{Step: step})
	if message := commandFailureMessage(err, classifyCommandFailure(err)); !strings.Contains(message, "failed step: "+step) || strings.Contains(message, "printed above") {
		t.Fatalf("message = %q", message)
	}
	result := classifyCLIJSONError(err)
	if result.Code != "update_rolled_back" || result.FailedStep != step || !strings.Contains(result.Message, step) || !result.Retryable {
		t.Fatalf("json = %+v", result)
	}
	if bare := classifyCLIJSONError(hostinstall.ErrUpdateNotReady); bare.Code != "update_rolled_back" || bare.FailedStep != "" {
		t.Fatalf("a rollback without a step = %+v", bare)
	}
}

type steppedInstallFailure struct{}

func (steppedInstallFailure) Error() string {
	return "installing failed at step: install Paperboat machine guard"
}
func (steppedInstallFailure) FailedStep() string { return "install Paperboat machine guard" }

// An install step failure carries its step into the JSON error and never points at output --json does not print.
func TestInstallStepFailureJSONCarriesItsFailedStep(t *testing.T) {
	result := classifyCLIJSONError(fmt.Errorf("install: %w", steppedInstallFailure{}))
	if result.FailedStep != "install Paperboat machine guard" || strings.Contains(result.Message, "printed above") {
		t.Fatalf("json = %+v", result)
	}
}

func TestUpdateControlFailureExplainsQuarantinedRelease(t *testing.T) {
	err := updateControlFailure("install approved update", &updated.ControlError{Code: "release_quarantined"})
	if err == nil || err.Error() != "This version was rolled back on this machine after a failed update, so it will not be installed again; a newer release will install normally." {
		t.Fatalf("quarantined release error = %v", err)
	}
}

// After a rolled-back update, `pb update --json` answered control_request_failed with the generic message instead of
// the quarantine refusal (proof-final-winpool-14-rollback.out, 2 Dec).
func TestDownloadQuarantinedReleaseAnswersReleaseQuarantined(t *testing.T) {
	err := updateControlFailure("download signed update", &updated.ControlError{Code: "release_quarantined", Message: "worker release is quarantined"})
	encoded := classifyCLIJSONFailure(err, classifyCommandFailure(err))
	raw, _ := json.Marshal(encoded)
	if encoded.Code != "release_quarantined" || !strings.Contains(encoded.Message, "rolled back") {
		t.Fatalf("json=%s", raw)
	}
}
