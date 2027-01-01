//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// A root step whose restore did not finish exits RollbackIncompleteExitCode, which pb reports as
// service.ErrLifecycleRollbackIncomplete, not "approve administrator access".
func TestUnfinishedRestoreIsReported(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; echo 'undoing the previous service: not ready' >&2; exit "+strconv.Itoa(RollbackIncompleteExitCode))
	_, err := installService(t.Context(), executable, source, server)
	message := runtimeFailureMessage(err)
	if !errors.Is(err, service.ErrLifecycleRollbackIncomplete) || !strings.Contains(message, "restoring the previous state did not finish") || strings.Contains(message, "administrator access") {
		t.Fatalf("unfinished restore = %q (%v), want its own recovery message", message, err)
	}
}
