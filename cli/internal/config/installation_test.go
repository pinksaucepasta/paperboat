package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallationIDIsKeptAndReplacedWhenInvalid(t *testing.T) {
	dir := t.TempDir()
	first, err := InstallationID(dir)
	if err != nil || !validInstallationID(first) {
		t.Fatalf("first id %q: %v", first, err)
	}
	if again, err := InstallationID(dir); err != nil || again != first {
		t.Fatalf("second read %q, want %q: %v", again, first, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "installation-id"), []byte("bad id!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fresh, err := InstallationID(dir); err != nil || fresh == first || !validInstallationID(fresh) {
		t.Fatalf("after a damaged file %q: %v", fresh, err)
	}
}
