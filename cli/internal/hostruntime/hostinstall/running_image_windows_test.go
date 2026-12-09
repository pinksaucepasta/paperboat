//go:build windows

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// Pairing pins the image it runs from: its digest is the file's, the pinned file cannot be renamed away while the
// install copies it, and a different file at the path (one swapped in after start) is refused.
func TestPinRunningImageRefusesASwappedExecutable(t *testing.T) {
	pinned, err := pinRunningImage()
	if err != nil {
		t.Fatalf("this test binary's own image was refused: %v", err)
	}
	length, sum, err := installsource.Digest(pinned.path)
	if err != nil || pinned.length != length || pinned.sha256 != sum {
		t.Fatalf("pinned digest %d %s, file %d %s (%v)", pinned.length, pinned.sha256, length, sum, err)
	}
	if err := os.Rename(pinned.path, pinned.path+".moved"); err == nil {
		_ = os.Rename(pinned.path+".moved", pinned.path)
		t.Fatal("the pinned executable could be renamed away")
	}
	pinned.close()

	image, err := runningImageName()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pinned %s, mapped image %s, TEMP %s", pinned.path, image, os.Getenv("TEMP")) // 8.3 names show here
	swapped := filepath.Join(t.TempDir(), "pb.exe")
	if err := os.WriteFile(swapped, []byte("MZ swapped"), 0o755); err != nil {
		t.Fatal(err)
	}
	if other, err := pinExecutable(swapped, image); err == nil {
		other.close()
		t.Fatal("a file other than the running image was pinned for install")
	}
}
