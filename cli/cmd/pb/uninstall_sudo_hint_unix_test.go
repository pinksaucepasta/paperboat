//go:build !windows

package main

import (
	"errors"
	"strings"
	"testing"
)

// When the system runtime was not removed, uninstall keeps user state for the retry, and the retry needs root: the
// message says how to finish. Other failures keep the plain retry line.
func TestUninstallNamesSudoWhenTheSystemRuntimeWasNotRemoved(t *testing.T) {
	failed := uninstallCleanupError{err: errors.Join(
		uninstallStepFailure{name: uninstallSystemRuntimeStep, err: errors.New("complete uninstall requires administrator approval")},
		uninstallStepFailure{name: "remove user Paperboat state", err: errors.New("retained")},
	)}
	if message := failed.Error(); !strings.Contains(message, "Run `sudo pb uninstall` to finish removing Paperboat.") || strings.Contains(message, "Retry `pb uninstall`") {
		t.Fatalf("message = %q", message)
	}
	other := uninstallCleanupError{err: uninstallStepFailure{name: "stop local daemon", err: errors.New("busy")}}
	if message := other.Error(); !strings.HasSuffix(message, "Retry `pb uninstall`.") || strings.Contains(message, "sudo") {
		t.Fatalf("message = %q", message)
	}
}
