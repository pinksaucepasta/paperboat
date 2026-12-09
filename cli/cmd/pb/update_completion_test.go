//go:build linux || darwin

package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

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
