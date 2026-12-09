//go:build windows

package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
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

// Re-review attack: the genuine image renamed away after its name was looked up, and another file put at that old
// name, matches the old name by file ID (pinExecutable alone accepts it); the image's name after the pin differs, so
// pinImage refuses it.
func TestPinImageRefusesAFileAtTheImagesOldName(t *testing.T) {
	image, err := runningImageName()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	genuine, evil := executable+".genuine", filepath.Join(filepath.Dir(executable), "evil.exe")
	if err := os.Rename(executable, genuine); err != nil {
		t.Fatalf("rename the running image: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(executable)
		_ = os.Remove(evil)
		if err := os.Rename(genuine, executable); err != nil {
			t.Errorf("restore the test binary: %v", err)
		}
	})
	if err := os.WriteFile(evil, []byte("MZ evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(evil, executable); err != nil { // another link of evil at the image's old name
		t.Fatal(err)
	}
	if moved, err := runningImageName(); err != nil || strings.EqualFold(moved, image) {
		t.Fatalf("the image's name did not follow its rename: %s (%v)", moved, err)
	}
	if other, err := pinExecutable(executable, image); err == nil {
		other.close() // the file at the old name matches it by ID: this is the hole pinImage closes
	}
	if other, err := pinImage(executable, image); err == nil {
		other.close()
		t.Fatal("a file put at the running image's old name was pinned for install")
	}
}
