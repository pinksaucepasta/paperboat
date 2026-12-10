//go:build windows

package installlock

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The machine lock is a Global object per state root (elevated: cli/tools/win-test-exec/elevated_tests.txt): held
// while its handle is open, refused to a second taker, free again once closed.
// Mutation that fails it: tryMachine treating ERROR_ALREADY_EXISTS as taken.
func TestTheMachineLockIsAGlobalObject(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "run")))
	release, err := Try()
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("a second Try of the machine lock = %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	again, err := Try()
	if err != nil {
		t.Fatalf("Try after the holder released = %v", err)
	}
	_ = again()
}
