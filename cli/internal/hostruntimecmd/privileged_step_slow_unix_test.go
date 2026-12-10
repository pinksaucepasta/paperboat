//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Main 15fc66e584 TestASlowPrivilegedInstallStepIsNotReportedAsFailed (install_slow_step_unix_test.go:21).
// dadape, 2026-11-26: the privileged install step ran past pb install's own deadline; killing sudo left the root step
// finishing the install while pb reported "failed". The caller's deadline does not cut the root step short: it runs
// to its end and the install succeeds (install_unix.go:132-134: the AfterFunc cancels on Ctrl-C only).
// Adapted: the one-service install has a single step ("__runtime-service install"), so success is the step's own
// completion marker plus a nil error, not "the install went on to the next step".
func TestASlowPrivilegedInstallStepIsNotReportedAsFailed(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	finished := filepath.Join(filepath.Dir(executable), "step-finished")
	fakePrivilegedStep(t, "cat >/dev/null; sleep 3; touch "+finished)
	// The step sleeps longer than the caller's whole deadline, so the deadline expires during the step.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := installService(ctx, executable, source, server)
	if _, statErr := os.Stat(finished); statErr != nil {
		t.Fatalf("the privileged step was killed at the caller's deadline: %v (install error: %v)", statErr, err)
	}
	if err != nil {
		t.Fatalf("a slow privileged step that finished was reported as %q (%v)", runtimeFailureMessage(err), err)
	}
}
