//go:build darwin || linux

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
)

// Main 15fc66e584 TestFailedInstallStepKeepsItsPrintedReasonInTheCause (install_running_inventory_unix_test.go:256).
// L337: a privileged install step that failed printed its reason to the terminal only; the local failure record held
// "exit status 1". The step's last stderr is kept in the error's causes (install_unix.go:152, stderrReason).
func TestFailedInstallStepKeepsItsPrintedReasonInTheCause(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; echo 'the daemon did not become ready on the new version' >&2; exit 1")
	_, err := installService(t.Context(), executable, source, server)
	if err == nil || !strings.Contains(causetext.Text(err), "the daemon did not become ready on the new version") {
		t.Fatalf("cause text of a failed install step = %q (err %v), want the step's printed reason", causetext.Text(err), err)
	}
}
