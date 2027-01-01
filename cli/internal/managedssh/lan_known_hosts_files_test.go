package managedssh

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestExistingFilesReadsNamesWithSpaces(t *testing.T) {
	dir := t.TempDir()
	plain, spaced := filepath.Join(dir, "known"), filepath.Join(dir, "my known hosts")
	for _, name := range []string{plain, spaced} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for list, want := range map[string][]string{
		plain + " " + spaced:                         {plain, spaced},
		spaced + " " + filepath.Join(dir, "missing"): {spaced},
		filepath.Join(dir, "missing") + " " + plain:  {plain},
		"none": nil, "": nil,
	} {
		if got := existingFiles(list); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", list, got, want)
		}
	}
}
