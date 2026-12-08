//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func useForegroundLayout(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	saveForegroundLayout(t)
	savedBinary, savedRoot, savedNoSystemd := foregroundBinary, foregroundPurgeAsRoot, NoSystemd
	t.Setenv("HOME", filepath.Join(root, "root"))
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	if err := applyUserForegroundLayout(os.Getenv); err != nil {
		t.Fatal(err)
	}
	foregroundBinary = filepath.Join(root, "usr/local/bin/pb")
	foregroundPurgeAsRoot = func() bool { return true }
	NoSystemd = func() bool { return true }
	t.Cleanup(func() { foregroundBinary, foregroundPurgeAsRoot, NoSystemd = savedBinary, savedRoot, savedNoSystemd })
	owner := filepath.Join(root, "tmp", "paperboat-"+strconv.Itoa(os.Geteuid()), "paperboat-session-owner")
	for _, dir := range []string{filepath.Join(foregroundState, "host"), foregroundHostdDir, foregroundUpdatedDir, owner, filepath.Dir(foregroundBinary)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(foregroundState, "host/identity.json"), filepath.Join(foregroundHostdDir, "control.sock"), foregroundBinary} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// G-07 stock root container: uninstall said uninstalled:true and left the binary, the supervisor state, its
// socket directories and /tmp/paperboat-<uid>.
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

// A non-root container uninstall removes the supervisor's state, socket and session-owner directories too (they
// were left behind); only root also removes the system binary.
func TestPurgeForegroundLayoutRemovesANonRootLayout(t *testing.T) {
	useForegroundLayout(t)
	foregroundPurgeAsRoot = func() bool { return false }
	if err := purgeForegroundLayout(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{foregroundState, foregroundHostdDir, foregroundUpdatedDir} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived a non-root uninstall: %v", path, err)
		}
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		t.Fatalf("a non-root uninstall removed the system binary: %v", err)
	}
}

// G-07/G-52: stopping the daemon removed a leftover supervisor's whole layout, including the running
// /usr/local/bin/pb; the system purge (and reset) that followed then failed resolving it ("Could not remove
// /usr/local/bin/pb: no such file or directory", exit 1). The fallback keeps the binary for the final purge.
func TestLeftoverSupervisorPurgeKeepsTheRunningBinary(t *testing.T) {
	useForegroundLayout(t)
	if err := realPurgeLeftoverForeground(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		t.Fatalf("the leftover purge removed the running pb: %v", err)
	}
	if _, err := os.Lstat(foregroundState); !os.IsNotExist(err) {
		t.Fatalf("supervisor state survived: %v", err)
	}
}

// G-07 user mode: a non-root uninstall in a container cannot remove root's /usr/local/bin/pb and must say so.
func TestForegroundBinaryLeftNamesRootsBinaryForAUser(t *testing.T) {
	useForegroundLayout(t)
	foregroundPurgeAsRoot = func() bool { return false }
	if got := ForegroundBinaryLeft(); got != foregroundBinary {
		t.Fatalf("ForegroundBinaryLeft() = %q, want %q", got, foregroundBinary)
	}
	foregroundPurgeAsRoot = func() bool { return true }
	if got := ForegroundBinaryLeft(); got != "" {
		t.Fatalf("root removes the binary itself; got %q", got)
	}
	foregroundPurgeAsRoot = func() bool { return false }
	if err := os.Remove(foregroundBinary); err != nil {
		t.Fatal(err)
	}
	if got := ForegroundBinaryLeft(); got != "" {
		t.Fatalf("no binary left; got %q", got)
	}
}
