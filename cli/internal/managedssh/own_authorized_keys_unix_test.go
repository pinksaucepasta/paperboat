//go:build darwin || linux

package managedssh

import (
	"os"
	"path/filepath"
	"testing"
)

// sshd in a pod whose home others can write gets keys only from a .ssh that is the user's own and closed to others.
func TestOwnAuthorizedKeys(t *testing.T) {
	home, uid := t.TempDir(), uint32(os.Geteuid())
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "authorized_keys"), []byte("key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys, err := OwnAuthorizedKeys(home, uid); err != nil || string(keys) != "key\n" {
		t.Fatalf("own keys: %q %v", keys, err)
	}
	if keys, err := OwnAuthorizedKeys(home, uid+1); err == nil {
		t.Fatalf("another user's .ssh gave %q", keys)
	}
	if err := os.Chmod(directory, 0o777); err != nil {
		t.Fatal(err)
	}
	if keys, err := OwnAuthorizedKeys(home, uid); err == nil {
		t.Fatalf("a .ssh open to others gave %q", keys)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	link := t.TempDir()
	if err := os.Symlink(directory, filepath.Join(link, ".ssh")); err != nil {
		t.Fatal(err)
	}
	if keys, err := OwnAuthorizedKeys(link, uid); err == nil {
		t.Fatalf("a linked .ssh gave %q", keys)
	}
}
