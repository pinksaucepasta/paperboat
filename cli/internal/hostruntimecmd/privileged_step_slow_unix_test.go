//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The caller's deadline does not cut the root step short: it runs to its end and the install succeeds.
// Only Ctrl-C cancels it.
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
