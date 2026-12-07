//go:build darwin || linux

package service

import (
	"os"
	"path/filepath"
	"testing"
)

// Root prepares the log folder inside the operator's home: a symlinked step is refused, never followed.
func TestPrepareOperatorLogDirectoryFollowsNoSymlink(t *testing.T) {
	home := t.TempDir()
	for range 2 {
		if err := prepareOperatorLogDirectory(home, os.Geteuid(), os.Getegid()); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Lstat(filepath.Join(home, "Library", "Logs", "Paperboat")); err != nil || !info.IsDir() {
		t.Fatalf("log folder: %v", err)
	}
	planted, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(planted, "Library")); err != nil {
		t.Fatal(err)
	}
	if err := prepareOperatorLogDirectory(planted, os.Geteuid(), os.Getegid()); err == nil {
		t.Fatal("followed a symlinked Library")
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("wrote through the link: %v %v", entries, err)
	}
}
