package shorttemp

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

func TestDirIsShortSymlinkFreeAndRemoved(t *testing.T) {
	var dir string
	t.Run("inner", func(t *testing.T) {
		dir = Dir(t)
		if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
			t.Fatalf("dir %q is not its own real path: %q, %v", dir, real, err)
		}
		if runtime.GOOS != "windows" && len(dir) > 40 { // Windows has no unix socket path limit to protect
			t.Fatalf("dir %q is too long for socket paths", dir)
		}
	})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("dir %q was not removed: %v", dir, err)
	}
}

func TestLocalRootIsPrivateToOneTest(t *testing.T) {
	var first, second string
	t.Run("first", func(t *testing.T) {
		first = LocalRoot(t)
		if got := localtestroot.Root(); got != first {
			t.Fatalf("local root = %q, want %q", got, first)
		}
	})
	t.Run("second", func(t *testing.T) { second = LocalRoot(t) })
	if first == second || localtestroot.Root() == first || localtestroot.Root() == second {
		t.Fatalf("local roots leaked between tests: first %q, second %q, after %q", first, second, localtestroot.Root())
	}
}

// A root the test set itself (not the TestMain root) is kept, and a second LocalRoot call in the same test returns the
// root the first call set instead of replacing state written through it.
func TestLocalRootKeepsARootTheTestSetItself(t *testing.T) {
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	own := filepath.Join(base, "own")
	MarkSharedLocalRoot(shared)
	t.Cleanup(func() { MarkSharedLocalRoot("") })
	t.Setenv(localtestroot.EnvName, own)
	if got := LocalRoot(t); got != own || localtestroot.Root() != got {
		t.Fatalf("LocalRoot replaced the test's own root: got %q, root %q", got, localtestroot.Root())
	}
}

func TestLocalRootIsStableWithinOneTest(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	MarkSharedLocalRoot(shared)
	t.Cleanup(func() { MarkSharedLocalRoot("") })
	t.Setenv(localtestroot.EnvName, shared)
	first := LocalRoot(t)
	if first == shared || LocalRoot(t) != first {
		t.Fatalf("LocalRoot in one test gave %q, then changed", first)
	}
}
