package hostinstall

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A mount under the state directory (P2 parks a login user's FUSE mount under root/parked) is never entered: its
// files stay, everything else is removed, and the error names the mount.
func TestRemoveTreeStopsAtAnotherFilesystem(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting a tmpfs needs root; the non-root link cases are TestUninstallRemovesExactlyTheOwnedPaths")
	}
	base := filepath.Join(t.TempDir(), "base")
	mount := filepath.Join(base, "root", "parked", "m")
	if err := os.MkdirAll(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "root", "ours"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mount("tmpfs", mount, "tmpfs", 0, "size=1m"); err != nil {
		t.Skipf("cannot mount a tmpfs here: %v", err)
	}
	t.Cleanup(func() { syscall.Unmount(mount, syscall.MNT_DETACH) })
	inside := filepath.Join(mount, "theirs")
	if err := os.WriteFile(inside, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := removeTree(base)
	if err == nil || !strings.Contains(err.Error(), "unmount it first") {
		t.Fatalf("removeTree = %v, want the mount named", err)
	}
	if data, err := os.ReadFile(inside); err != nil || string(data) != "not ours" {
		t.Fatalf("the mount was entered: %q %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(base, "root", "ours")); !os.IsNotExist(err) {
		t.Fatalf("a file beside the mount stayed: %v", err)
	}
}
