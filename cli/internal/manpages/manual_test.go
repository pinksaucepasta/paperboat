package manpages

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The pages are installed by shared/clidocs/maninstall; pb's failure message names no path.
func TestManualFailureKeepsTheCauseAndNamesNoPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "man1"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := Install(dir)
	if err == nil || errors.Unwrap(err) == nil || strings.Contains(err.Error(), dir) {
		t.Fatalf("error = %v", err)
	}
}
