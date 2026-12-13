//go:build windows

package hostinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// covR3win05ErrRegisterAtRestart is the registration failure the sentinel test returns.
var covR3win05ErrRegisterAtRestart = errors.New("covR3win05: registering the aside file for deletion at restart")

// A running pb.exe cannot be deleted, but Windows renames it: deleteAtRestart must move it aside so the name is
// free for a reinstall at once, and register exactly that aside path for deletion at the next restart.
func TestCovR3Win05DeleteAtRestartMovesLockedFileAsideAndRegistersIt(t *testing.T) {
	image := filepath.Join(longPathTempDir(t), "pb.exe")
	_, stop := startRunningImage(t, image)
	defer stop()
	registered := recordRestartDeletions(t)

	if err := deleteAtRestart(image); err != nil {
		t.Fatalf("deleteAtRestart of a running image: %v", err)
	}
	if _, err := os.Lstat(image); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the running image kept its name after being moved aside: %v", err)
	}
	if len(*registered) != 1 {
		t.Fatalf("deletion-at-restart registrations = %v, want exactly the aside path", *registered)
	}
	aside := (*registered)[0]
	if !strings.HasPrefix(aside, image+".delete-") {
		t.Fatalf("registered path %q is not the aside name for %q", aside, image)
	}
	if info, err := os.Lstat(aside); err != nil || info.IsDir() {
		t.Fatalf("the aside file %q is not on disk as a file: %v", aside, err)
	}
	entries, err := os.ReadDir(filepath.Dir(image))
	if err != nil {
		t.Fatal(err)
	}
	var asides []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "pb.exe.delete-") {
			asides = append(asides, entry.Name())
		}
	}
	if len(asides) != 1 || filepath.Join(filepath.Dir(image), asides[0]) != aside {
		t.Fatalf("aside files on disk = %v, want only the registered %q", asides, aside)
	}
}

// When registering the aside file fails, deleteAtRestart must propagate that error (not swallow it and report
// the original name freed while nothing is scheduled to remove the aside copy). The rename still happens
// first, and the registered target must be the aside path, never the original.
func TestCovR3Win05DeleteAtRestartPropagatesRegisterError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pb.exe")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := deleteWindowsFileAtRestart
	t.Cleanup(func() { deleteWindowsFileAtRestart = restore })
	var registered []string
	deleteWindowsFileAtRestart = func(p *uint16) error {
		registered = append(registered, windows.UTF16PtrToString(p))
		return covR3win05ErrRegisterAtRestart
	}

	err := deleteAtRestart(path)
	if !errors.Is(err, covR3win05ErrRegisterAtRestart) {
		t.Fatalf("err = %v, want the registration error propagated", err)
	}
	if len(registered) != 1 {
		t.Fatalf("registrations = %v, want exactly one attempt", registered)
	}
	if !strings.HasPrefix(registered[0], path+".delete-") {
		t.Fatalf("registered path %q is not the aside name for %q", registered[0], path)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the original name was not freed by the rename: %v", err)
	}
	if _, err := os.Lstat(registered[0]); err != nil {
		t.Fatalf("the registered aside file is not on disk: %v", err)
	}
}
