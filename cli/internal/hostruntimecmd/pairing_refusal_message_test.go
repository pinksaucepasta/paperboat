package hostruntimecmd

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// A taken name prints its reason and the next step, never "exit status 1" or the
// generic line.
func TestPairingRefusalMessages(t *testing.T) {
	if got := runtimeFailureMessage(errors.Join(errors.New("request"), bootstrap.ErrMachineNameTaken, bootstrap.NameHolder{Sentence: "A service named nas already exists. Choose another name."})); got != "A service named nas already exists. Choose another name."+machineNameTakenRecovery {
		t.Fatalf("name taken: %q", got)
	}
	if got := runtimeFailureMessage(errors.Join(errors.New("request"), bootstrap.ErrTeamSSORequired)); got != teamSSOMessage {
		t.Fatalf("team SSO: %q", got)
	}
}
