package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Foreign paths are found before the removal steps; a path a step removed since is not "left in place" (a macOS
// root uninstall listed user/runtime folders the system state removal had already taken).
func TestLeftInPlaceListsOnlyPathsThatStillExist(t *testing.T) {
	dir := t.TempDir()
	kept, removed, file := filepath.Join(dir, "kept"), filepath.Join(dir, "removed"), filepath.Join(dir, "notes.txt")
	for _, path := range []string{kept, removed} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	found := []string{kept, removed, file}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	if got := stillPresent(found); !slices.Equal(got, []string{kept, file}) {
		t.Fatalf("stillPresent = %q, want the kept folder and file only", got)
	}
	if !slices.Equal(found, []string{kept, removed, file}) {
		t.Fatalf("stillPresent changed its argument: %q", found)
	}
}
