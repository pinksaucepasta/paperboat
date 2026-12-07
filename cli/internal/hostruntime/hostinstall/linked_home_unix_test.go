//go:build darwin || linux

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"
)

// macOS root's home (/var/root) is reached through a link: the directory it names is checked, not the spelling.
func TestInstallDirectoryReachedThroughALinkIsCheckedWhereItResolves(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "private", "var", "root")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "private", "var"), filepath.Join(base, "var")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "var", "root")
	if err := checkOwnedDirectory(linked, os.Getuid()); err != nil {
		t.Fatalf("home below a link refused: %v", err)
	}
	if err := checkOwnedDirectory(linked, os.Getuid()+1); err == nil {
		t.Fatal("another account's directory accepted through a link")
	}
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := checkOwnedDirectory(linked, os.Getuid()); err == nil {
		t.Fatal("a directory others can write accepted through a link")
	}
}
