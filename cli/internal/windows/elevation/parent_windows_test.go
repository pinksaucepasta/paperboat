//go:build windows

package elevation

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A process started by this test (with this test's token) sees its parent as elevated exactly when this test is: false
// in the standard pass (the case of a UAC re-run or a runas started by a standard process), true in the elevated one.
func TestParentElevationIsTheStartersToken(t *testing.T) { checkParentElevation(t, false) }

// The same check in the elevated pass (elevated_tests.txt).
func TestParentElevationIsTheStartersTokenElevated(t *testing.T) { checkParentElevation(t, true) }

func checkParentElevation(t *testing.T, elevated bool) {
	if os.Getenv("PB_TEST_PARENT_ELEVATION") == "child" {
		fmt.Printf("parent-elevated=%v\n", IsParentProcessElevated())
		return
	}
	if IsCurrentProcessElevated() != elevated {
		t.Skipf("this pass is not the elevated=%v one", elevated)
	}
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "PB_TEST_PARENT_ELEVATION=child")
	out, err := child.Output()
	if err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
	if want := fmt.Sprintf("parent-elevated=%v", elevated); !strings.Contains(string(out), want) {
		t.Fatalf("child said %q, want %s", out, want)
	}
}
