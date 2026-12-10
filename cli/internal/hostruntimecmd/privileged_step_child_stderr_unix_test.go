//go:build darwin || linux

package hostruntimecmd

import "testing"

// Main 15fc66e584 TestAPrivilegedStepLeavingAChildOnStderrSucceeds (install_slow_step_unix_test.go:108). A privileged
// step that exits 0 but leaves a started service holding stderr (systemctl/launchctl starting a daemon) succeeded:
// WaitDelay's exec.ErrWaitDelay must not turn it into a failure (install_unix.go:148).
func TestAPrivilegedStepLeavingAChildOnStderrSucceeds(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; /bin/sleep 8 & exit 0")
	if _, err := installService(t.Context(), executable, source, server); err != nil {
		t.Fatalf("a clean exit with a child on stderr was a failure: %q (%v)", runtimeFailureMessage(err), err)
	}
}
