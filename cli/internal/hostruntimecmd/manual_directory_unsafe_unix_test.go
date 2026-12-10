//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Restored from main (update_manuals_unix_test.go): root never creates or writes the system manual directory below
// an ancestor another account can change. The temporary directory's ancestry (a sticky, world-writable /tmp, a
// test-user-owned folder) is exactly such an ancestry, so nothing may be created below it, whoever runs the test.
func TestSystemManualDirectoryRejectsUnsafeAncestor(t *testing.T) {
	root := t.TempDir()
	if err := prepareSystemManualDirectory(filepath.Join(root, "uncreated", "man1")); err == nil {
		t.Fatal("accepted a writable or user-owned ancestor")
	}
	if _, err := os.Lstat(filepath.Join(root, "uncreated")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a descendant under an unsafe ancestor: %v", err)
	}
	// The root install step goes through the same check: no manual is written there either.
	manuals := filepath.Join(root, "share", "man")
	if err := installSystemManuals(manuals); err == nil {
		t.Fatal("the root install step wrote manuals below an unsafe ancestor")
	}
	if _, err := os.Lstat(filepath.Join(root, "share")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the root install step created a directory below an unsafe ancestor: %v", err)
	}
	if err := prepareSystemManualDirectory("relative/man1"); err == nil {
		t.Fatal("accepted a relative manual directory")
	}
}
