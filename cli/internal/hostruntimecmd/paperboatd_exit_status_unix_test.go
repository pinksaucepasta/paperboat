//go:build darwin || linux

package hostruntimecmd

import (
	"os/exec"
	"testing"
)

// The host child's own exit status is the status paperboatd acts on (restart on 3); a signal death has no status and
// reads as 1 (main 15fc66e584 TestExitStatusKeepsHostdsStatus).
func TestExitStatusKeepsTheHostChildsStatus(t *testing.T) {
	for want, script := range map[int]string{0: "exit 0", 7: "exit 7", 3: "exit 3", 1: "kill -9 $$"} {
		if got := exitStatus(exec.Command("sh", "-c", script).Run()); got != want {
			t.Fatalf("%q exit status = %d, want %d", script, got, want)
		}
	}
}
