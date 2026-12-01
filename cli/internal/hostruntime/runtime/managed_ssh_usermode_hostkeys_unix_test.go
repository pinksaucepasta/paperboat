//go:build linux || darwin

package runtime

import (
	"os"
	"path/filepath"
	"slices"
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
	for _, path := range existingSSHHostPublicKeyPathsUnix() {
		if filepath.Dir(path) == dir {
			t.Fatalf("system mode looks in the user's key directory: %s", path)
		}
	}
	// A machine without readable keys in /etc/ssh gets an error; one with them must not publish the user's.
	if system, err := readSSHHostPublicKeysUnix(); err == nil && slices.Contains(system, keys[0]) {
		t.Fatalf("system mode published the user's key: %q", system)
	}
}
