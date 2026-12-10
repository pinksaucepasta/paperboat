//go:build !windows

package installlock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The machine lock is a file beside the run directory, so it needs neither the state root (a first install takes the
// lock before creating it) nor survives inside it (uninstall removes it while holding the lock).
// Mutation that fails it: the lock file inside statedir.Base() or RunDir() (opening it fails: they do not exist).
func TestTheMachineLockSitsBesideTheRunDirectory(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	release, err := Try()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := os.Lstat(filepath.Join(root, fileName)); err != nil {
		t.Fatalf("the lock is not beside the run directory: %v", err)
	}
	if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("a second Try of the machine lock = %v", err)
	}
}
