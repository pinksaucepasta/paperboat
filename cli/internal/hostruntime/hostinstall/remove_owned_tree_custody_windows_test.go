//go:build windows

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// Restored from main 15fc66e584 (purge_shared_native_windows_test.go) onto the one-service Uninstall, which removes
// ProgramData\Paperboat and Program Files\Paperboat with removeOwnedTree: what it may remove is decided by the root's
// owner, and nothing outside the tree is reached through a link in it.

// A tree another account owns is not Paperboat's to remove: it is refused and left as it is.
func TestRemoveOwnedTreeRefusesARootAnotherAccountOwns(t *testing.T) {
	root := t.TempDir() // owned by the unelevated account running the test
	handle, err := openWindowsDirectoryNoFollow(root, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	windows.CloseHandle(handle)
	if err != nil {
		t.Fatal(err)
	}
	if owner, _, err := descriptor.Owner(); err != nil {
		t.Fatal(err)
	} else if statedir.TrustedWindowsOwner(owner) {
		t.Skip("needs the unelevated pass: an elevated token's folders are owned by Administrators")
	}
	file := filepath.Join(root, "kept.txt")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	registered := recordRestartDeletions(t)

	if err := removeOwnedTree(root); err == nil {
		t.Fatal("a tree another account owns was removed")
	}
	if body, err := os.ReadFile(file); err != nil || string(body) != "kept" {
		t.Fatalf("the refused tree changed: %q %v", body, err)
	}
	if len(*registered) != 0 {
		t.Fatalf("the refused tree was left to the restart: %v", *registered)
	}
}

// A hard link or a symbolic link in the tree is removed itself; the file it names outside the tree keeps its bytes.
func TestRemoveOwnedTreeLeavesLinkedFilesOutsideTheTree(t *testing.T) {
	requireElevatedForOwnedTree(t) // the owner check, and creating a symbolic link
	base := longPathTempDir(t)
	outside, root := filepath.Join(base, "outside"), filepath.Join(base, "root")
	for _, dir := range []string{outside, filepath.Join(root, "logs")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	hardTarget, symTarget := filepath.Join(outside, "hard.txt"), filepath.Join(outside, "sym.txt")
	for _, path := range []string{hardTarget, symTarget} {
		if err := os.WriteFile(path, []byte("foreign"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(hardTarget, filepath.Join(root, "logs", "hard.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symTarget, filepath.Join(root, "logs", "sym.log")); err != nil {
		t.Fatal(err)
	}
	registered := recordRestartDeletions(t)

	if err := removeOwnedTree(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the tree is still there: %v", err)
	}
	for _, path := range []string{hardTarget, symTarget} {
		if body, err := os.ReadFile(path); err != nil || string(body) != "foreign" {
			t.Fatalf("%s outside the tree changed: %q %v", path, body, err)
		}
	}
	if len(*registered) != 0 {
		t.Fatalf("left to the restart although nothing was in use: %v", *registered)
	}
}
