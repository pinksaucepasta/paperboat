package hostruntimecmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// A taken name and any other server refusal print the reason and the next step, never "exit status 1" or the
// generic line.
func TestPairingRefusalMessages(t *testing.T) {
	if got := runtimeFailureMessage(errors.Join(errors.New("request"), bootstrap.ErrMachineNameTaken)); got != machineNameTakenMessage {
		t.Fatalf("name taken: %q", got)
	}
	got := runtimeFailureMessage(errors.Join(errors.New("request"), &bootstrap.ServerRefusal{Status: 409, Code: "x", Message: "Pairing is paused for this workspace."}))
	if !strings.Contains(got, "Pairing is paused for this workspace") || got == genericRuntimeFailure {
		t.Fatalf("server refusal: %q", got)
	}
}
