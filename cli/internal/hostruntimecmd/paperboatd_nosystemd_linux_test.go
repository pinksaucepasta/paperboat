//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

// The real NoSystemd (paperboatd_linux.go) stats systemdRunDir: through that test seam a missing directory
// means no systemd, and the same path once present means systemd runs — never the host's actual /run.
func TestNoSystemdFollowsTheSystemdRunDirectory(t *testing.T) {
	old := systemdRunDir
	t.Cleanup(func() { systemdRunDir = old })
	systemdRunDir = filepath.Join(t.TempDir(), "system")
	if !NoSystemd() {
		t.Fatal("a machine without /run/systemd/system (a stock container) was taken to run systemd")
	}
	if err := os.Mkdir(systemdRunDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if NoSystemd() {
		t.Fatal("a machine running systemd was taken to have no init")
	}
}
