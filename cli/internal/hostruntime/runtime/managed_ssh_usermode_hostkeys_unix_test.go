//go:build linux || darwin

package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// A user-mode machine publishes its own sshd's host keys (owned by the user, in its key directory); system mode
// still reads only root's.
func TestUserModeReadsTheUsersOwnHostKeys(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a caller that is not root")
	}
	dir := t.TempDir()
	key := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAonuBw7PaD+214NxAVb1UwkLzJYWq0VRmpbM2EXsBhg\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh_host_ed25519_key.pub"), []byte(key), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(usermode.SSHHostKeyEnv, dir)
	t.Setenv(usermode.Env, "1")
	keys, err := readSSHHostPublicKeysUnix()
	if err != nil || len(keys) != 1 {
		t.Fatalf("user mode: keys %q, %v; want the user's own key", keys, err)
	}
	t.Setenv(usermode.Env, "")
	if keys, err := readSSHHostPublicKeysUnix(); err == nil && len(keys) == 1 && keys[0] == keys[0] && filepath.Dir(existingSSHHostPublicKeyPathsUnix()[0]) == dir {
		t.Fatal("system mode read the user's key directory")
	}
}
