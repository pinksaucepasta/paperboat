// Package shorttemp creates test directories that are safe for Unix sockets and for code that
// refuses symlinked ancestors. macOS temporary directories live under /var/folders (a symlink to
// /private/var) and, with the test name appended, exceed the 104-byte socket path limit.
package shorttemp

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// Dir returns an empty directory with a short, symlink-free path, removed when the test ends.
func Dir(t testing.TB) string {
	t.Helper()
	base := os.TempDir()
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "pb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	OwnByUser(t, dir)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// LocalRoot points the test local root (below which statedir keeps Base and RunDir, and the install lock) at a new short directory
// for this test alone and returns it. A test that writes state through statedir calls it, so what it leaves never reaches another
// test of the package, whatever the package's TestMain set. Like t.Setenv, it cannot be used by a parallel test.
func LocalRoot(t testing.TB) string {
	t.Helper()
	dir := Dir(t)
	t.Setenv(localtestroot.EnvName, dir)
	return dir
}
