package hostruntimecmd

import (
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
)

// pb daemon __runtime-bootstrap on an unsupported Windows shows the refusal itself, not "host runtime command failed;
// run pb doctor", and it is not reported as a fault in pb. Mutation that fails it: hostinstall.UnsupportedWindowsError
// missing from runtimeFailureMessage or expectedRuntimeFailure.
func TestUnsupportedWindowsIsShownAsItselfAndNotReported(t *testing.T) {
	err := fmt.Errorf("bootstrap: %w", &hostinstall.UnsupportedWindowsError{Build: 19045})
	if message := runtimeFailureMessage(err); message != "Paperboat needs Windows 11, or Windows Server 2022 or newer. This computer runs build 19045." {
		t.Fatalf("message = %q", message)
	}
	if !expectedRuntimeFailure(err) {
		t.Fatal("an unsupported Windows is reported as a fault in pb")
	}
}
