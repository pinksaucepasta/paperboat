//go:build unix

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// The session owner's install directories must be root-owned, except in user mode, where they are the invoking
// user's own (a container started with --user).
func TestSecureRootDirectoryByMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a caller that is not root")
	}
	path := filepath.Join(t.TempDir(), "host")
	t.Setenv(usermode.Env, "")
	if err := secureRootDirectory(path, 0o755); err == nil {
		t.Fatal("system mode accepted a directory owned by a non-root user")
	}
	t.Setenv(usermode.Env, "1")
	if err := secureRootDirectory(path, 0o755); err != nil {
		t.Fatalf("user mode refused its own directory: %v", err)
	}
}
