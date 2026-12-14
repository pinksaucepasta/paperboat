// Package shorttemp creates test directories that are safe for Unix sockets and for code that
// refuses symlinked ancestors. macOS temporary directories live under /var/folders (a symlink to
// /private/var) and, with the test name appended, exceed the 104-byte socket path limit.
package shorttemp

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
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

var (
	localRootMu          sync.Mutex
	localRootShared      string
	localRootSharedSet   bool
	localRootsByTest     = map[testing.TB]string{}
	localRootRecordedFor = map[testing.TB]bool{}
)

// MarkSharedLocalRoot records the per-process root a package's TestMain set ("" clears the record), so LocalRoot can
// tell that shared root apart from one a test set itself.
func MarkSharedLocalRoot(root string) {
	localRootMu.Lock()
	defer localRootMu.Unlock()
	localRootShared, localRootSharedSet = root, root != ""
}

// LocalRoot points the test local root (below which statedir keeps Base and RunDir, and the install lock) at a new short directory
// for this test alone and returns it. A test that writes state through statedir calls it, so what it leaves never reaches another
// test of the package, whatever the package's TestMain set. Like t.Setenv, it cannot give a parallel test its own root.
// A test that already set its own root (anything but the TestMain root MarkSharedLocalRoot recorded, including a root an
// earlier LocalRoot call in the same test set) keeps it: later calls in the same test return that root instead of replacing
// state the test already wrote through it.
func LocalRoot(t testing.TB) string {
	t.Helper()
	current := localtestroot.Root()
	localRootMu.Lock()
	shared, sharedSet := localRootShared, localRootSharedSet
	recorded := localRootRecordedFor[t]
	localRootMu.Unlock()
	if sharedSet && current != shared {
		recordLocalRoot(t, current, recorded)
		return current
	}
	if current != "" {
		localRootMu.Lock()
		mine, ok := localRootsByTest[t]
		localRootMu.Unlock()
		if ok && mine == current {
			return current
		}
	}
	dir := Dir(t)
	t.Setenv(localtestroot.EnvName, dir)
	recordLocalRoot(t, dir, recorded)
	return dir
}

func recordLocalRoot(t testing.TB, root string, alreadyRecorded bool) {
	localRootMu.Lock()
	localRootsByTest[t] = root
	localRootRecordedFor[t] = true
	localRootMu.Unlock()
	if alreadyRecorded {
		return
	}
	t.Cleanup(func() {
		localRootMu.Lock()
		delete(localRootsByTest, t)
		delete(localRootRecordedFor, t)
		localRootMu.Unlock()
	})
}
