package elevation

import (
	"testing"
	"time"
)

// Each requested action has its own bound: browser HTTPS the activation budget, a purge the purge budget.
func TestOperationDurationBoundsEachAction(t *testing.T) {
	if got := operationDuration(OperationRuntimeService, ActionBrowserDomain); got != RuntimeActivationDuration {
		t.Fatalf("browser domain duration = %s, want %s", got, RuntimeActivationDuration)
	}
	if got := operationDuration(OperationRuntimeService, ActionPurge); got != PurgeDuration {
		t.Fatalf("purge duration = %s, want %s", got, PurgeDuration)
	}
	if got := operationDuration(OperationRuntimeService, "removed"); got != MaxOperationDuration {
		t.Fatalf("unknown action duration = %s, want %s", got, MaxOperationDuration)
	}
	// Below the maintenance window, and above the 77 s + 60 s a real in-place update took on Windows (see the constant).
	if RuntimeActivationDuration < 150*time.Second || RuntimeActivationDuration >= MaxOperationDuration {
		t.Fatalf("invalid runtime activation duration %s", RuntimeActivationDuration)
	}
	if RuntimeInstallRecoveryDuration != 31*time.Minute || RuntimeInstallDuration != RuntimeInstallRecoveryDuration+RuntimeActivationDuration {
		t.Fatalf("install durations recovery=%s install=%s", RuntimeInstallRecoveryDuration, RuntimeInstallDuration)
	}
}
