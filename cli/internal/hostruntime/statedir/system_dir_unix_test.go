//go:build linux || darwin

package statedir

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// D10: outside user mode every ancestor of a system directory must be root's (here also this account's, to run
// unprivileged) and closed to group and others; a link is followed and its target checked the same way.
func TestOpenSystemDirRefusesAGroupWritableAncestor(t *testing.T) {
	self := uint32(os.Geteuid())
	t.Cleanup(SetTrustedOwnerForTest(func(uid uint32) bool { return uid == 0 || uid == self }))
	// The walk starts at a directory this test owns, so the host's /tmp and its parents decide nothing.
	top := t.TempDir()
	if err := os.Chmod(top, 0o755); err != nil {
		t.Fatal(err)
	}
	old := systemRoot
	systemRoot = top
	t.Cleanup(func() { systemRoot = old })
	open := filepath.Join(top, "open")
	inner := filepath.Join(open, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o775); err != nil {
		t.Fatal(err)
	}
	// As root on macOS the folder is root:wheel, whose group write trusted_unix.go counts as root's own
	// (ownerpath.RootOnlyGroup); give it a shared group. Linux keeps testing root:root.
	if os.Geteuid() == 0 && runtime.GOOS == "darwin" {
		if err := os.Chown(open, -1, 20); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(top, "link")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{inner, filepath.Join(link, "inner")} {
		fd, err := openSystemDir(path, false)
		if err == nil {
			unix.Close(fd)
		}
		var custody *CustodyError
		if !errors.As(err, &custody) || !custody.OpenToOthers || !custody.Folder || filepath.Base(custody.Path) != "open" {
			t.Fatalf("%s: err = %v, want the group-writable ancestor refused", path, err)
		}
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	fd, err := openSystemDir(filepath.Join(link, "inner"), false)
	if err != nil {
		t.Fatalf("a closed chain through a link refused: %v", err)
	}
	unix.Close(fd)
}

// A chain owned by root and closed to others passes with the production owner rule.
func TestOpenSystemDirAcceptsARootChain(t *testing.T) {
	fd, err := openSystemDir("/usr", false)
	if err != nil {
		t.Fatalf("/usr refused: %v", err)
	}
	unix.Close(fd)
}

// The run directory's parent as the OS ships it must pass: macOS's /var/run is /private/var/run, root:daemon 0775, and
// a fresh macOS paperboatd refused it, so the socket directory was never made.
func TestOpenSystemDirAcceptsTheRunDirParent(t *testing.T) {
	fd, err := openSystemDir(filepath.Dir(platformRun()), false)
	if err != nil {
		t.Fatalf("%s refused: %v", filepath.Dir(platformRun()), err)
	}
	unix.Close(fd)
}
