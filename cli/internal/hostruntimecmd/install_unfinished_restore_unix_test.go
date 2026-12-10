//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Main 15fc66e584 TestUnfinishedRestoreIsReportedAndRunsNoInventory (install_running_inventory_unix_test.go:288),
// client side; the one-service install has no inventory step, so only the report is left to check. A root step whose
// restore did not finish exits RollbackIncompleteExitCode; across sudo that was a plain exit status, and pb told the
// user to approve administrator access. It is now service.ErrLifecycleRollbackIncomplete with its own message.
// Mutation that fails it: runPrivilegedInstall without the exitStatus(err) == RollbackIncompleteExitCode mapping.
func TestUnfinishedRestoreIsReported(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; echo 'undoing the previous service: not ready' >&2; exit "+strconv.Itoa(RollbackIncompleteExitCode))
	_, err := installService(t.Context(), executable, source, server)
	message := runtimeFailureMessage(err)
	if !errors.Is(err, service.ErrLifecycleRollbackIncomplete) || !strings.Contains(message, "restoring the previous state did not finish") || strings.Contains(message, "administrator access") {
		t.Fatalf("unfinished restore = %q (%v), want its own recovery message", message, err)
	}
}
