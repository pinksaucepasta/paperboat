package sharedfolder

import (
	"io"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOpenGivesWhatWindowsHides(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, "secret", "a.txt"))
	name, err := syscall.UTF16PtrFromString(filepath.Join(folder, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetFileAttributes(name, syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM); err != nil {
		t.Fatal(err)
	}
	file, _, err := Open(openRoot(t, folder), "secret/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if body, err := io.ReadAll(file); err != nil || string(body) != "content of a.txt" {
		t.Fatalf("body = %q, %v", body, err)
	}
}

// A junction needs no rights to make, unlike a symlink.
func TestAJunctionIsALink(t *testing.T) {
	folder, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "secret.txt"))
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(folder, "junction"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
	if file, _, err := Open(openRoot(t, folder), "junction/secret.txt"); err == nil {
		file.Close()
		t.Fatal("opened through a junction")
	}
	directory, _, err := Open(openRoot(t, folder), ".")
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	if infos, leftOut, err := ListShared(directory, 10); err != nil || len(infos) != 0 || !leftOut {
		t.Fatalf("%v, left out %v, %v", infos, leftOut, err)
	}
}
