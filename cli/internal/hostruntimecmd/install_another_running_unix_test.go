//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
)

// Main 15fc66e584 TestASecondInstallSaysAnotherInstallIsRunning (install_slow_step_unix_test.go:128), client side.
// The install lock is root's (hostinstall takes it in the root step), so the refusal crosses sudo as an exit status:
// the root step exits MaintenanceBusyExitCode for installlock.ErrBusy, and pb names the other install instead of
// "approve administrator access". Mutation that fails it: runPrivilegedInstall without the MaintenanceBusyExitCode
// mapping, or serviceFailureExitCode without installlock.ErrBusy.
func TestASecondInstallSaysAnotherInstallIsRunning(t *testing.T) {
	if code := serviceFailureExitCode(installlock.ErrBusy); code != MaintenanceBusyExitCode {
		t.Fatalf("the root step exits %d for a held install lock, want %d", code, MaintenanceBusyExitCode)
	}
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; echo '"+installlock.ErrBusy.Error()+"' >&2; exit "+strconv.Itoa(MaintenanceBusyExitCode))
	_, err := installService(t.Context(), executable, source, server)
	message := runtimeFailureMessage(err)
	if !errors.Is(err, installlock.ErrBusy) || !strings.Contains(message, "another Paperboat install or update is running") || strings.Contains(message, "administrator access") {
		t.Fatalf("second install said %q (%v)", message, err)
	}
}
