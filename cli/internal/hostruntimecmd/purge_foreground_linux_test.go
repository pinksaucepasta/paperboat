//go:build linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// useForegroundLayout gives a container layout under a temporary root: the statedir base and run directory with a
// file each, the session-owner runtime directory, and a pb at foregroundBinary.
func useForegroundLayout(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv(localtestroot.EnvName, root)
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	savedBinary, savedRoot, savedNoSystemd := foregroundBinary, foregroundPurgeAsRoot, NoSystemd
	t.Cleanup(func() { foregroundBinary, foregroundPurgeAsRoot, NoSystemd = savedBinary, savedRoot, savedNoSystemd })
	foregroundBinary = filepath.Join(root, "usr/local/bin/pb")
	foregroundPurgeAsRoot = func() bool { return true }
	NoSystemd = func() bool { return true }
	for _, dir := range append(foregroundStatePaths(), filepath.Dir(foregroundBinary)) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(statedir.Base(), "install.json"), filepath.Join(statedir.RunDir(), "admin.sock"), foregroundBinary} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// G-07/G-52 (main): removing a leftover supervisor's layout also removed the running /usr/local/bin/pb, and the
// system purge that followed failed resolving it. The leftover purge removes the state and keeps the binary.
func TestLeftoverSupervisorPurgeKeepsTheRunningBinary(t *testing.T) {
	useForegroundLayout(t)
	if err := purgeForegroundState(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		t.Fatalf("the leftover purge removed the running pb: %v", err)
	}
	for _, path := range foregroundStatePaths() {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s survived the purge: %v", path, err)
		}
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
	NoSystemd = func() bool { return false }
	if got := ForegroundBinaryLeft(); got != "" {
		t.Fatalf("a systemd machine has no container binary; got %q", got)
	}
	NoSystemd = func() bool { return true }
	if err := os.Remove(foregroundBinary); err != nil {
		t.Fatal(err)
	}
	if got := ForegroundBinaryLeft(); got != "" {
		t.Fatalf("no binary left; got %q", got)
	}
}
