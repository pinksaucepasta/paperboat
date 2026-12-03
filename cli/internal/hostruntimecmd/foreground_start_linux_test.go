//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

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

// One supervisor per machine: while one holds the lock, a second cannot take it.
func TestForegroundLockAllowsOneSupervisor(t *testing.T) {
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "foreground.lock")
	first, held, _ := lockForeground()
	if !held || first == nil {
		t.Fatal("the first supervisor did not get the lock")
	}
	if second, held, _ := lockForeground(); held || second != nil {
		t.Fatal("a second supervisor got the lock")
	}
	if !foregroundRunning() {
		t.Fatal("a pairing would start a second supervisor next to the running one")
	}
	first.Close()
	if again, held, _ := lockForeground(); !held || again == nil {
		t.Fatal("the lock was not free after the supervisor stopped")
	} else {
		again.Close()
	}
}

// A /run that cannot hold the lock file (read-only root) does not stop the supplied image's entrypoint.
func TestForegroundLockSkippedWhenUnwritable(t *testing.T) {
	old := foregroundLockPath
	t.Cleanup(func() { foregroundLockPath = old })
	foregroundLockPath = filepath.Join(t.TempDir(), "missing", "foreground.lock")
	if lock, held, _ := lockForeground(); !held || lock != nil {
		t.Fatal("an unwritable lock path refused the supervisor")
	}
}
