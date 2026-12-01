package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPruneEmptyParentRemovesOnlyAnEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	empty := filepath.Join(root, "Paperboat")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParent(empty)
	if _, err := os.Lstat(empty); !os.IsNotExist(err) {
		t.Fatalf("empty Paperboat folder survived: %v", err)
	}

	kept := filepath.Join(root, "Kept")
	if err := os.MkdirAll(filepath.Join(kept, "user-file"), 0o700); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParent(kept)
	if _, err := os.Lstat(filepath.Join(kept, "user-file")); err != nil {
		t.Fatalf("non-empty folder was touched: %v", err)
	}
	pruneEmptyParent(filepath.Join(root, "missing"))
}
