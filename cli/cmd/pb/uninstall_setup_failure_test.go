package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// diagnostics/last-setup-failure.json is Paperboat's and is removed with the state root, or pb doctor on the next fresh
// install would report it as a current failure.
func TestUninstallRemovesTheLastSetupFailureRecord(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for layout, root := range map[string]string{
		"linux XDG state": filepath.Join(base, ".local", "state", "paperboat"),
		"app state":       filepath.Join(base, "Paperboat", "state"),
	} {
		file := filepath.Join(root, "diagnostics", lastSetupFailureFile)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(`{"operation":"login"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if left := foreignUserPaths([]string{root}, nil); len(left) != 0 {
			t.Fatalf("%s: reported as not Paperboat's: %v", layout, left)
		}
		if err := removePathPreserving(root, nil); err != nil {
			t.Fatalf("%s: %v", layout, err)
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: the state root survived: %v", layout, err)
		}
	}
}
