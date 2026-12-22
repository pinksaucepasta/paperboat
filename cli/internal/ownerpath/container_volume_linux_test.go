package ownerpath

import (
	"os"
	"path/filepath"
	"testing"
)

// A runAsNonRoot pod's volume is root's and writable by others; only a mount point, only in a container and only in
// user mode is accepted. /usr and /etc stand in for volumes: directories root owns.
func TestContainerVolume(t *testing.T) {
	oldMode, oldPath := userMode, mountInfoPath
	t.Cleanup(func() { userMode, mountInfoPath = oldMode, oldPath })
	own := t.TempDir()
	mountInfoPath = filepath.Join(t.TempDir(), "mountinfo")
	mounts := func(root string) {
		text := "1 0 0:40 / / ro,relatime - " + root + " root ro\n2 1 8:1 /pods/x /usr rw,relatime shared:1 - ext4 /dev/sda1 rw\n3 1 8:1 /pods/y " + own + " rw - ext4 /dev/sda1 rw\n"
		if err := os.WriteFile(mountInfoPath, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, wanted map[string]bool) {
		t.Helper()
		for path, want := range wanted {
			if got := ContainerVolume(path); got != want {
				t.Errorf("%s, %s: %v, want %v", what, path, got, want)
			}
		}
	}
	mounts("overlay")
	userMode = func() bool { return true }
	wanted := map[string]bool{"/usr": true, "/etc": false, "/": false, "/usr/bin": false, "/proc/self/root/usr": false}
	if os.Geteuid() != 0 {
		wanted[own] = false // a mount, but not root's
	}
	check("a container without root", wanted)
	userMode = func() bool { return false }
	check("a root install", map[string]bool{"/usr": false})
	userMode = func() bool { return true }
	mounts("ext4")
	check("a computer", map[string]bool{"/usr": false})
}
