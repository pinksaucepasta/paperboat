//go:build darwin || linux

package hostruntimecmd

import "testing"

// A step that exits 0 but leaves a started service holding stderr succeeded: exec.ErrWaitDelay must not
// turn it into a failure.
func TestAPrivilegedStepLeavingAChildOnStderrSucceeds(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; /bin/sleep 8 & exit 0")
	if _, err := installService(t.Context(), executable, source, server); err != nil {
		t.Fatalf("a clean exit with a child on stderr was a failure: %q (%v)", runtimeFailureMessage(err), err)
	}
}
