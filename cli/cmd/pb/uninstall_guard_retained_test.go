package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const guardKeptSentence = "The machine guard cleanup did not finish: its state was kept so the retry can finish it, and nothing else was removed."

func failedGuardUninstall(t *testing.T) error {
	t.Helper()
	removed := false
	err := uninstallGuardFirst(t.Context(), func(context.Context) error {
		return errors.New("PRIVATE_GUARD_FAILURE_PAYLOAD")
	}, func(context.Context) error { removed = true; return nil })
	if err == nil || removed {
		t.Fatalf("err=%v removed=%v; want the failed purge to stop the removal", err, removed)
	}
	return uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: err}}
}

// Restored from main 15fc66e584 daemoncmd TestMachineGuardUninstallReportsRetainedStateOnFailure: on main
// `pb daemon machine-guard uninstall --json` listed what it retained; the guard's removal is now pb uninstall's
// purge, and its JSON failure names the machine guard stage, without the private cause.
func TestUninstallJSONNamesTheKeptMachineGuardState(t *testing.T) {
	var output bytes.Buffer
	if err := writeCLIJSONError(&output, failedGuardUninstall(t)); err != nil {
		t.Fatal(err)
	}
	var envelope cliJSONEnvelope
	if err := json.Unmarshal(output.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.OK || envelope.Error == nil || envelope.Error.Stage != "machine_guard" || envelope.Error.Code != "purge_machine_guard_failed" || !strings.Contains(envelope.Error.Message, guardKeptSentence) {
		t.Fatalf("the kept machine guard state is not reported: %s", output.String())
	}
	if strings.Contains(output.String(), "PRIVATE_GUARD_FAILURE_PAYLOAD") {
		t.Fatal("the purge's private cause leaked into the JSON")
	}
}

// Restored from main 15fc66e584 daemoncmd TestMachineGuardUninstallHumanReportsSafetyRetention: the human message of
// a failed uninstall says the machine guard's state was kept for the retry, not only which step failed.
func TestUninstallMessageNamesTheKeptMachineGuardState(t *testing.T) {
	message := failedGuardUninstall(t).Error()
	if !strings.Contains(message, "Failed: "+uninstallSystemRuntimeStep) || !strings.Contains(message, guardKeptSentence) {
		t.Fatalf("message = %q", message)
	}
	if strings.Contains(message, "PRIVATE_GUARD_FAILURE_PAYLOAD") {
		t.Fatalf("the purge's private cause is in the message: %q", message)
	}
	other := uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: errors.New("busy")}}
	if strings.Contains(other.Error(), "machine guard") {
		t.Fatalf("a failure that is not the guard's purge names the guard: %q", other.Error())
	}
}
