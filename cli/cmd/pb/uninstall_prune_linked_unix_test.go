//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Restored from main TestPurgeSharedPayloadParentLifetime (hostruntimecmd/purge_unix_test.go:494),
// adapted to the tip owner: pruneEmptyParent keeps a parent that is not a plain empty directory.
// TestPruneEmptyParentRemovesOnlyAnEmptyDirectory covers empty, non-empty and missing parents;
// a linked or non-directory parent must stay untouched (the Lstat/!IsDir guard).
func TestPruneEmptyParentKeepsALinkedOrNonDirectoryParent(t *testing.T) {
	root := t.TempDir()

	// A link to an empty directory: neither the link nor its target is removed.
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "Paperboat")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParent(link)
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the linked parent was removed or replaced: %v", err)
	}
	if info, err := os.Lstat(real); err != nil || !info.IsDir() {
		t.Fatalf("the directory behind the link was touched: %v", err)
	}

	// A dangling link is not a directory either.
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParent(dangling)
	if info, err := os.Lstat(dangling); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the dangling link was removed or replaced: %v", err)
	}

	// A regular file where the parent directory stood keeps its contents.
	file := filepath.Join(root, "afile")
	if err := os.WriteFile(file, []byte("user file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParent(file)
	if data, err := os.ReadFile(file); err != nil || string(data) != "user file\n" {
		t.Fatalf("the regular file was changed: %q %v", data, err)
	}
}
