//go:build !windows

package rootupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func TestCheckBinaryLocationRefusesUserOwnedBinary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	binary := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(binary, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(binary), 0o755); err != nil { // whatever this account's umask is
		t.Fatal(err)
	}
	if err := checkBinaryLocation(binary); err == nil {
		t.Fatal("accepted a binary owned by a non-root user")
	}
	t.Setenv(usermode.Env, "1") // a container run with --user updates its own pb
	if err := checkBinaryLocation(binary); err != nil {
		t.Fatalf("refused this user's own binary in user mode: %v", err)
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

// A staged build stays 0700 (root only) until swapIn renames it into place; the installed binary is 0755.
func TestStagedBinaryIsPrivateUntilSwappedIn(t *testing.T) {
	h := setup(t, oldVersion)
	original := swapStaged
	t.Cleanup(func() { swapStaged = original })
	var staged os.FileMode
	swapStaged = func(ctx context.Context, path, binary, version string) error {
		if info, err := os.Stat(path); err == nil {
			staged = info.Mode().Perm()
		}
		return original(ctx, path, binary, version)
	}
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	info, err := os.Stat(h.binary)
	if err != nil || staged != 0o700 || info.Mode().Perm() != 0o755 {
		t.Fatalf("staged mode %v, installed %v, %v", staged, info, err)
	}
}
