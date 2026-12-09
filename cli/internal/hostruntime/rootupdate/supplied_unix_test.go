//go:build !windows

package rootupdate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// trustOwner: a file the test user creates is already owned by the daemon's owner (user mode).
func trustOwner(*testing.T, string) {}

// A link is never followed (O_NOFOLLOW), even to a trusted regular file, and a pipe never blocks the open.
func TestApplySuppliedRefusesALinkAndAPipe(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	target := suppliedFile(t, "supplied binary")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	h.refuse(link, true, ErrInvalidSupplied)
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	h.refuse(pipe, true, ErrInvalidSupplied)
}
