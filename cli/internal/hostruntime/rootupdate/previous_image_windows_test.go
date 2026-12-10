//go:build windows

package rootupdate

import (
	"os"
	"path/filepath"
	"testing"
)

// Restored from main 15fc66e584 TestWindowsRuntimeSlotRotationKeepsTheRollbackImage: the image a rollback needs is
// never deleted before its replacement is complete. savePrevious copies to a temporary file and renames it over
// pb.previous, so a failed copy leaves the old rollback image, and a good one replaces it without leftovers
// (replace.go savePrevious). Elevated only: root\update must be SYSTEM + Administrators (testRoot).
func TestWindowsSavePreviousFailureKeepsTheRollbackImage(t *testing.T) {
	testRoot(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	writeFile(t, binary, "version one")
	digest, length, err := savePrevious(binary)
	if err != nil {
		t.Fatal(err)
	}
	if digest != digestOf("version one") || length != int64(len("version one")) {
		t.Fatalf("recorded digest %s length %d", digest, length)
	}
	if _, _, err := savePrevious(dir); err == nil {
		t.Fatal("a folder was saved as the previous binary")
	}
	requireFileBody(t, PreviousBinary(), "version one")
	writeFile(t, binary, "version two")
	if digest, _, err = savePrevious(binary); err != nil || digest != digestOf("version two") {
		t.Fatalf("second save: digest %s, err %v", digest, err)
	}
	requireFileBody(t, PreviousBinary(), "version two")
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(PreviousBinary()), ".pb.previous-*")); len(left) != 0 {
		t.Fatalf("temporary copies left: %v", left)
	}
	if _, err := os.Lstat(PreviousBinary()); err != nil {
		t.Fatal(err)
	}
}
