//go:build darwin || linux

package hostruntimecmd

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
)

// A failed privileged step's last stderr is kept in the error's causes, not only printed.
func TestFailedInstallStepKeepsItsPrintedReasonInTheCause(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "cat >/dev/null; echo 'the daemon did not become ready on the new version' >&2; exit 1")
	_, err := installService(t.Context(), executable, source, server)
	if err == nil || !strings.Contains(causetext.Text(err), "the daemon did not become ready on the new version") {
		t.Fatalf("cause text of a failed install step = %q (err %v), want the step's printed reason", causetext.Text(err), err)
	}
	// Its caller prints it already (the step's stderr is the terminal's); --json and the report still get it.
	if cause, shown := FailureCause(err); cause != "the daemon did not become ready on the new version" || !shown {
		t.Fatalf("FailureCause = %q, %v; want the step's reason, already shown", cause, shown)
	}
}
