//go:build windows

package elevation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// Elevated pass (elevated_tests.txt): a process whose elevated parent already exited answers false, whether the
// parent's id is gone or reused by a newer process. The test starts an elevated child, which starts the grandchild
// and exits; only then does the grandchild look at its parent.
func TestParentElevationIsFalseOnceTheElevatedParentExited(t *testing.T) {
	dir := os.Getenv("PB_TEST_PARENT_EXITED_DIR")
	switch os.Getenv("PB_TEST_PARENT_EXITED") {
	case "child":
		grandchild := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		grandchild.Env = append(os.Environ(), "PB_TEST_PARENT_EXITED=grandchild")
		if err := grandchild.Start(); err != nil {
			t.Fatal(err)
		}
		return // exits now; the grandchild runs on
	case "grandchild":
		for i := 0; i < 200; i++ { // until the test says the child exited (at most 20 s)
			if _, err := os.Stat(filepath.Join(dir, "child-exited")); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		answer := filepath.Join(dir, "answer")
		if os.WriteFile(answer+".tmp", []byte(fmt.Sprintf("parent-elevated=%v", IsParentProcessElevated())), 0o600) == nil {
			_ = os.Rename(answer+".tmp", answer) // the test reads it whole or not at all
		}
		return
	}
	if !IsCurrentProcessElevated() {
		t.Skip("needs the elevated pass: the exited parent must have been elevated")
	}
	dir = t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "PB_TEST_PARENT_EXITED=child", "PB_TEST_PARENT_EXITED_DIR="+dir)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "child-exited"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if answer, err := os.ReadFile(filepath.Join(dir, "answer")); err == nil && len(answer) > 0 {
			if string(answer) != "parent-elevated=false" {
				t.Fatalf("grandchild of an exited elevated parent said %q", answer)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the grandchild did not answer within 30 s")
}
