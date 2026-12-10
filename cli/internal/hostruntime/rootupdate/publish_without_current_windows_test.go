//go:build windows

package rootupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 TestWindowsRuntimeSlotRotationWithoutCurrentKeepsTheRollback
// (staged_runtime_windows_test.go:175) onto the one-slot updater: publishing the staged image when no current
// pb.exe exists must not delete the only good rollback image. Here the rollback image is pb.previous in the
// update directory (saved by savePrevious, replace.go), separate from the slot swapIn rotates (replace_windows.go
// swapIn ignores ErrNotExist when moving the absent pb.exe aside): a publish into an empty bin folder installs the
// new pb.exe and leaves pb.previous exactly as it was. Elevated (testRoot, like
// TestWindowsSavePreviousFailureKeepsTheRollbackImage).
func TestWindowsPublishWithoutCurrentKeepsTheRollbackImage(t *testing.T) {
	testRoot(t)
	previousSource := filepath.Join(t.TempDir(), "pb.exe")
	writeFile(t, previousSource, "previous")
	if _, _, err := savePrevious(previousSource); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(binDir(t, statedir.WindowsBinaryDACL), "pb.exe")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatalf("publishing with no current pb.exe: %v", err)
	}
	requireFileBody(t, binary, "new binary")
	requireFileBody(t, PreviousBinary(), "previous")
	if aside, _ := filepath.Glob(filepath.Join(filepath.Dir(binary), "pb.old-*.exe")); len(aside) != 0 {
		t.Fatalf("a moved-aside image was left: %v", aside)
	}
	if _, err := os.Lstat(PreviousBinary()); err != nil {
		t.Fatal(err)
	}
}
