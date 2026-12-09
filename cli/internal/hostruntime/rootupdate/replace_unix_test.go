//go:build !windows

package rootupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckBinaryLocationRefusesUserOwnedBinary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	binary := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(binary, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkBinaryLocation(binary); err == nil {
		t.Fatal("accepted a binary owned by a non-root user")
	}
}

func TestCleanupRemovesStagedLeftovers(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb")
	leftover := filepath.Join(dir, ".pb.new-123")
	for _, path := range []string{binary, leftover} {
		if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cleanupReplaced(binary)
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatal("staged leftover kept")
	}
	if _, err := os.Lstat(binary); err != nil {
		t.Fatal("removed the binary")
	}
}
