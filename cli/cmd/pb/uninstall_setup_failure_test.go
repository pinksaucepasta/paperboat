package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Golden G-21 (Linux, macOS, Windows): pb uninstall left diagnostics/last-setup-failure.json, and pb doctor on the
// next fresh install read it back as a current failure. It is Paperboat's, so it is removed with the state root.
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
