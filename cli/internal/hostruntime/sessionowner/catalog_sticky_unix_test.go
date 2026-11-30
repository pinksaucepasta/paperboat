//go:build linux || darwin

package sessionowner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// User mode's socket parent /tmp/paperboat-<uid> passes: /tmp is root-owned and sticky. System mode keeps refusing
// a world-writable ancestor.
func TestCheckCatalogRootStickyParentByMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a caller that is not root")
	}
	info, err := os.Lstat("/tmp")
	if err != nil || info.Mode()&os.ModeSticky == 0 {
		t.Skip("no sticky /tmp")
	}
	dir, err := os.MkdirTemp("/tmp", "pbso-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(usermode.Env, "")
	if err := checkCatalogRoot(dir, ""); err == nil {
		t.Fatal("system mode accepted a user-owned directory under /tmp")
	}
	t.Setenv(usermode.Env, "1")
	if err := checkCatalogRoot(dir, ""); err != nil {
		t.Fatalf("user mode refused its own 0700 directory under sticky /tmp: %v", err)
	}
	if err := checkCatalogRoot(filepath.Join(dir), ""); err != nil {
		t.Fatal(err)
	}
}
