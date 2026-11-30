//go:build unix

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// ensureSharedUserParents repairs only paperboat's own two parents (root, root/users), never an ancestor such as
// /var/lib, and refuses a symlinked or foreign-owned parent instead of following or chmodding it.
func sharedParentsFixture(t *testing.T) (grand string, paths installPaths) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("needs a caller that is not root")
	}
	grand = filepath.Join(t.TempDir(), "varlib")
	if err := os.Mkdir(grand, 0o755); err != nil {
		t.Fatal(err)
	}
	return grand, installPaths{runtimeState: filepath.Join(grand, "paperboat", "users", "1000")}
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestEnsureSharedUserParentsNormalAndStrict(t *testing.T) {
	t.Setenv(usermode.Env, "1")
	grand, paths := sharedParentsFixture(t)
	if err := os.MkdirAll(filepath.Join(grand, "paperboat", "users"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(grand, "paperboat"), 0o700)
	if err := os.Chmod(grand, 0o700); err != nil { // a strict /var/lib
		t.Fatal(err)
	}
	if err := ensureSharedUserParents(paths); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(grand, "paperboat"), filepath.Join(grand, "paperboat", "users")} {
		if got := modeOf(t, p); got != 0o755 {
			t.Fatalf("%s mode %o, want 755", p, got)
		}
	}
	if got := modeOf(t, grand); got != 0o700 {
		t.Fatalf("ancestor outside paperboat changed to %o", got)
	}
}

func TestEnsureSharedUserParentsRefusesSymlinkedParent(t *testing.T) {
	t.Setenv(usermode.Env, "1")
	grand, paths := sharedParentsFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(grand, "paperboat")); err != nil {
		t.Fatal(err)
	}
	if err := ensureSharedUserParents(paths); err == nil {
		t.Fatal("followed a symlinked parent")
	}
	if got := modeOf(t, elsewhere); got != 0o700 {
		t.Fatalf("symlink target chmodded to %o", got)
	}
}

func TestEnsureSharedUserParentsRefusesForeignOwner(t *testing.T) {
	t.Setenv(usermode.Env, "") // system mode: only root may own them; the test user's dir is a foreign owner
	grand, paths := sharedParentsFixture(t)
	parent := filepath.Join(grand, "paperboat")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureSharedUserParents(paths); err == nil {
		t.Fatal("accepted a parent owned by another uid")
	}
	if got := modeOf(t, parent); got != 0o700 {
		t.Fatalf("foreign-owned parent chmodded to %o", got)
	}
}
