//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"
)

// Pairing as macOS root was refused because its home is below the /var link.
func TestCanonicalUserHomeResolvesALinkedHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "private", "root")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "private"), filepath.Join(base, "var")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(base, "var", "root"))
	if resolved, err := canonicalUserHome(); err != nil || resolved != home {
		t.Fatalf("home = %q, %v; want %q", resolved, err, home)
	}
}
