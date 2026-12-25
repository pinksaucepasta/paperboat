package sharedfolder

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOpenRefusesAFolderWindowsHides(t *testing.T) {
	folder := t.TempDir()
	write(t, filepath.Join(folder, "secret", "a.txt"))
	name, err := syscall.UTF16PtrFromString(filepath.Join(folder, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetFileAttributes(name, syscall.FILE_ATTRIBUTE_HIDDEN); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(openRoot(t, folder), "secret/a.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want not found", err)
	}
}
