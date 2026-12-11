//go:build linux || darwin

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"
)

// systemdRunning stats systemdRunDir: through that seam a missing path means no systemd and the same
// path as a directory means systemd runs — never the host's actual /run/systemd/system. A regular file
// at the path is not a booted systemd either: the probe requires a directory.
func TestCovHostInstASystemdRunningFollowsTheSystemdRunDirectory(t *testing.T) {
	old := systemdRunDir
	t.Cleanup(func() { systemdRunDir = old })
	systemdRunDir = filepath.Join(t.TempDir(), "system")
	if systemdRunning() {
		t.Fatal("a missing systemd run directory was taken for a booted systemd")
	}
	if err := os.WriteFile(systemdRunDir, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if systemdRunning() {
		t.Fatal("a regular file at the systemd run path was taken for a booted systemd")
	}
	if err := os.Remove(systemdRunDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(systemdRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if !systemdRunning() {
		t.Fatal("a systemd run directory was not taken for a booted systemd")
	}
}
