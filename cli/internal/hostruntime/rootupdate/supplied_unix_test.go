//go:build !windows

package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// tempDir is a 0700 folder: t.TempDir makes its own with 0777 minus the umask, which a 0002 umask leaves
// group-writable, and the custody checks refuse such a parent.
func tempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// trustOwner: a file the test user creates is already owned by the daemon's owner (user mode).
func trustOwner(*testing.T, string) {}

// A file others can write, a file with a second name, an unclean path and a world-writable parent directory (one
// that is not sticky) are all refused before a byte is read.
func TestApplySuppliedRefusesAnUntrustedFileOrPath(t *testing.T) {
	h := setup(t, oldVersion)
	h.reports(devVersion)
	writable := suppliedFile(t, "supplied binary")
	if err := os.Chmod(writable, 0o775); err != nil {
		t.Fatal(err)
	}
	h.refuse(writable, true, ErrInvalidSupplied)
	linked := suppliedFile(t, "supplied binary")
	if err := os.Link(linked, linked+".second"); err != nil {
		t.Fatal(err)
	}
	h.refuse(linked, true, ErrInvalidSupplied)
	clean := suppliedFile(t, "supplied binary")
	h.refuse(filepath.Dir(clean)+"/../"+filepath.Base(filepath.Dir(clean))+"/pb-supplied", true, ErrInvalidSupplied)
	open := suppliedFile(t, "supplied binary")
	if err := os.Chmod(filepath.Dir(open), 0o777); err != nil {
		t.Fatal(err)
	}
	h.refuse(open, true, ErrInvalidSupplied)
}

// A .pb-update name that is a pipe is refused at once: the custody check opens it without blocking and nothing opens
// it by name before that (an open of a pipe with no writer would hold the update lock forever, as root).
func TestApplySuppliedRefusesABundlePipeWithoutBlocking(t *testing.T) {
	h := setup(t, oldVersion)
	previous := buildinfo.DefaultReleaseURL
	t.Cleanup(func() { buildinfo.DefaultReleaseURL = previous })
	buildinfo.DefaultReleaseURL = "https://get.example.test"
	pipe := filepath.Join(tempDir(t), "release.pb-update")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := New(h.deps).ApplySupplied(context.Background(), pipe, true)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrInvalidSupplied) {
			t.Fatalf("err = %v, want %v", err, ErrInvalidSupplied)
		}
	case <-time.After(10 * time.Second):
		if writer, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			writer.Close() // releases the blocked open
		}
		t.Fatal("pb update --from blocked on a pipe")
	}
}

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

// A link above the file that an untrusted account owns is refused before the path is resolved; a path without one,
// or whose links are all trusted, passes.
func TestCheckLinkOwnersRefusesAnUntrustedLink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root: root-owned system links (macOS /var) would count as untrusted")
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	notMe := func(uid uint32) bool { return uid != uint32(os.Getuid()) }
	if err := checkLinkOwners(link, notMe); err == nil {
		t.Fatal("a link owned by an untrusted account was accepted")
	}
	if err := checkLinkOwners(real, notMe); err != nil {
		t.Fatalf("a path without an untrusted link: %v", err)
	}
	if err := checkLinkOwners(link, func(uint32) bool { return true }); err != nil {
		t.Fatalf("a trusted link: %v", err)
	}
}
