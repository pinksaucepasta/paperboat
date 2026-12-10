//go:build !windows

package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// A link above the file that an untrusted account owns is refused as the walk reaches it; a path without one, or
// whose links are all trusted, passes.
func TestWalkTrustedRefusesAnUntrustedLink(t *testing.T) {
	testRoot(t) // user mode: folders the test user owns are trusted
	real := tempDir(t)
	link := filepath.Join(tempDir(t), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	me := uint32(os.Getuid())
	notMe := func(uid uint32) bool { return uid != me }
	if _, err := walkTrusted(link, nil, notMe); err == nil {
		t.Fatal("a link owned by an untrusted account was accepted")
	}
	if _, err := walkTrusted(real, nil, notMe); err != nil {
		t.Fatalf("a path without an untrusted link: %v", err)
	}
	if got, err := walkTrusted(link, nil, func(uint32) bool { return true }); err != nil || filepath.Base(got) != filepath.Base(real) {
		t.Fatalf("a trusted link resolves to %q, %v", got, err)
	}
}

// recordLstat records every path the custody walk looks at.
func recordLstat(t *testing.T) *[]string {
	t.Helper()
	var seen []string
	previous := lstat
	t.Cleanup(func() { lstat = previous })
	lstat = func(path string) (os.FileInfo, error) {
		seen = append(seen, path)
		return os.Lstat(path)
	}
	return &seen
}

// The walk goes from / down and stops at the first folder it does not trust, so nothing below it (another account's
// folder, link target or mount point, whose FUSE daemon may never answer) is looked at: directly, and through a
// trusted link that leads there.
func TestOpenSuppliedNeverLooksBelowAnUntrustedFolder(t *testing.T) {
	testRoot(t)
	base := tempDir(t)
	open := filepath.Join(base, "open")
	if err := os.MkdirAll(filepath.Join(open, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(open, "sub", "pb"), []byte("supplied binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	seen := recordLstat(t)
	for _, path := range []string{filepath.Join(open, "sub", "pb"), filepath.Join(link, "sub", "pb")} {
		*seen = nil
		if file, err := openSupplied(path); err == nil {
			file.Close()
			t.Fatalf("%s: opened below a folder others can write", path)
		}
		for _, looked := range *seen {
			if strings.HasPrefix(looked, open+string(filepath.Separator)) {
				t.Fatalf("%s: looked at %s below the untrusted folder (all: %v)", path, looked, *seen)
			}
		}
	}
}

// A network or user-served mount on the way is refused before its folder is looked at, also when a local file
// system is mounted below it; one hidden by a later mount at the same point is not.
func TestWalkTrustedRefusesARemoteMountOnTheWay(t *testing.T) {
	testRoot(t)
	base, err := filepath.EvalSymlinks(tempDir(t)) // mount points are resolved paths (macOS /var is a link)
	if err != nil {
		t.Fatal(err)
	}
	fuse, nested := filepath.Join(base, "a"), filepath.Join(base, "a", "b")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	seen := recordLstat(t)
	if _, err := walkTrusted(nested, []mount{{base, "ext4"}, {fuse, "fuse.sshfs"}, {nested, "ext4"}}, func(uint32) bool { return true }); err == nil || !strings.Contains(err.Error(), "copy it to a local disk") {
		t.Fatalf("a local mount inside a FUSE mount: err = %v", err)
	}
	for _, looked := range *seen {
		if looked == fuse || strings.HasPrefix(looked, fuse+string(filepath.Separator)) {
			t.Fatalf("looked at %s on the FUSE mount", looked)
		}
	}
	if _, err := walkTrusted(nested, []mount{{fuse, "fuse"}, {fuse, "ext4"}}, func(uint32) bool { return true }); err != nil {
		t.Fatalf("a FUSE mount hidden by a later local mount at the same point: %v", err)
	}
}
