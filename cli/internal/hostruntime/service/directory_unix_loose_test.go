//go:build !windows

package service

import (
	"os"
	"path/filepath"
	"testing"
)

// A non-root user's loose ~/.config (Blacksmith ubuntu-24.04) must not block the user service; the user's
// directory is left as it is, and the directory Paperboat creates is still 0755 and its own.
func TestPrepareAtomicDirectoryAcceptsLooseUserParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root keeps the ancestor check for system declarations")
	}
	loose := filepath.Join(t.TempDir(), ".config")
	if err := os.Mkdir(loose, 0o777); err != nil || os.Chmod(loose, 0o777) != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(loose, "systemd", "user")
	if err := prepareAtomicDirectory(unit); err != nil {
		t.Fatalf("loose user parent refused: %v", err)
	}
	if err := atomicWrite(filepath.Join(unit, "paperboatd.service"), []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatalf("write under loose parent: %v", err)
	}
	if info, _ := os.Stat(loose); info.Mode().Perm() != 0o777 {
		t.Fatal("the user's directory was changed")
	}
	if info, _ := os.Stat(unit); info.Mode().Perm() != 0o755 {
		t.Fatalf("created directory mode %v", info.Mode().Perm())
	}
}
