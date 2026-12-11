//go:build windows

package hostinstall

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CheckWindowsRootDir gates writing paperboatd's log into root\logs: it must accept only a plain directory
// SYSTEM or Administrators own. A directory another account owns is refused (its owner keeps WRITE_DAC), and
// a missing path, a regular file, or a junction at the path is refused without being followed or moved.
func TestCovR3Win05CheckWindowsRootDirRefusesUntrustedNonDirectoryAndJunction(t *testing.T) {
	t.Run("administrators-owned directory is trusted", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "root")
		makeAdministratorsOwnedTreeRoot(t, root)
		if err := CheckWindowsRootDir(root); err != nil {
			t.Fatalf("CheckWindowsRootDir of an Administrators-owned directory: %v", err)
		}
	})

	t.Run("foreign-owned directory is refused", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "root")
		makeForeignOwnedTreeRoot(t, root)
		err := CheckWindowsRootDir(root)
		if err == nil {
			t.Fatal("a directory owned by BUILTIN\\Users was trusted")
		}
		if !strings.Contains(err.Error(), "another account owns") || !strings.Contains(err.Error(), root) {
			t.Fatalf("err = %v, want an ownership refusal naming %q", err, root)
		}
	})

	t.Run("missing path is refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "root")
		if err := CheckWindowsRootDir(path); err == nil {
			t.Fatal("a missing path was trusted")
		}
	})

	t.Run("regular file is refused and left intact", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "root")
		if err := os.WriteFile(path, []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := CheckWindowsRootDir(path)
		if err == nil {
			t.Fatal("a regular file was trusted as the root directory")
		}
		if !strings.Contains(err.Error(), "is not a plain directory") {
			t.Fatalf("err = %v, want the not-a-plain-directory refusal", err)
		}
		if body, readErr := os.ReadFile(path); readErr != nil || string(body) != "not a directory" {
			t.Fatalf("the refused file changed: %q %v", body, readErr)
		}
	})

	t.Run("junction is refused and left in place", func(t *testing.T) {
		// The junction lives in its own temp tree and is removed by name below, so cleanup never
		// walks through it into the target.
		link := filepath.Join(t.TempDir(), "root-link")
		target := t.TempDir()
		keep := filepath.Join(target, "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, output)
		}
		t.Cleanup(func() { _ = os.Remove(link) })

		err := CheckWindowsRootDir(link)
		if err == nil {
			t.Fatal("a junction at the root directory was trusted")
		}
		if !strings.Contains(err.Error(), "is not a plain directory") {
			t.Fatalf("err = %v, want the not-a-plain-directory refusal", err)
		}
		if !isReparsePoint(link) {
			t.Fatal("the refused junction was moved or removed")
		}
		if body, readErr := os.ReadFile(keep); readErr != nil || string(body) != "keep" {
			t.Fatalf("the junction target changed: %q %v", body, readErr)
		}
	})
}
