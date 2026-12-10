package hostruntimecmd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
)

// A machine key still enrolled in another account is dropped only by an uninstall: the pair failure says so.
func TestPairUnderAnotherAccountSaysUninstallFirst(t *testing.T) {
	message := runtimeFailureMessage(fmt.Errorf("pair: %w", bootstrap.ErrMachineOtherAccount))
	if message != otherAccountMessage || !strings.Contains(message, "Run `pb uninstall` first, then pair again.") {
		t.Fatalf("message = %q", message)
	}
}
