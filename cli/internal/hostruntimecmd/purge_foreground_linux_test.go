//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useForegroundLayout(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	saved := []string{foregroundState, foregroundHostdDir, foregroundUpdatedDir, foregroundBinary}
	savedRoot, savedNoSystemd := foregroundPurgeAsRoot, NoSystemd
	foregroundState = filepath.Join(root, "var/lib/paperboat")
	foregroundHostdDir = filepath.Join(root, "run/paperboat-hostd")
	foregroundUpdatedDir = filepath.Join(root, "run/paperboat-updated")
	foregroundBinary = filepath.Join(root, "usr/local/bin/pb")
	foregroundPurgeAsRoot = func() bool { return true }
	NoSystemd = func() bool { return true }
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	t.Cleanup(func() {
		foregroundState, foregroundHostdDir, foregroundUpdatedDir, foregroundBinary = saved[0], saved[1], saved[2], saved[3]
		foregroundPurgeAsRoot, NoSystemd = savedRoot, savedNoSystemd
	})
	for _, dir := range []string{filepath.Join(foregroundState, "runtime/host"), foregroundHostdDir, foregroundUpdatedDir, filepath.Join(root, "tmp/paperboat-10001/paperboat-session-owner-u10001-57080863c8935d2cda0b612388037733"), filepath.Dir(foregroundBinary)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(foregroundState, "runtime/host/identity.json"), filepath.Join(foregroundHostdDir, "control.sock"), foregroundBinary} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// G-07 stock root container: uninstall said uninstalled:true and left the binary, /var/lib/paperboat, the /run
// socket directories and /tmp/paperboat-10001.
func TestPurgeForegroundLayoutRemovesTheRootContainerLayout(t *testing.T) {
	useForegroundLayout(t)
	if err := purgeForegroundLayout(); err != nil {
		t.Fatal(err)
	}
	for _, path := range foregroundLayoutPaths() {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived uninstall: %v", path, err)
		}
	}
}

func TestPurgeForegroundLayoutFailsWhileAnythingRemains(t *testing.T) {
	useForegroundLayout(t)
	// A directory the purge cannot empty stands in for anything left behind.
	locked := filepath.Join(foregroundState, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root removes a read-only directory's entries")
	}
	err := purgeForegroundLayout()
	if err == nil || !strings.Contains(err.Error(), foregroundState) {
		t.Fatalf("purge reported success over a leftover: %v", err)
	}
}

func TestPurgeForegroundLayoutLeavesASystemdMachineAlone(t *testing.T) {
	useForegroundLayout(t)
	NoSystemd = func() bool { return false }
	if err := purgeForegroundLayout(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		t.Fatalf("a systemd machine's files were touched: %v", err)
	}
}
