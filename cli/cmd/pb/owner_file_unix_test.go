//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The runtime's descriptor and control token are trusted only from a 0600 file this user owns; for root, only
// from a directory no other user can write to.
func TestOwnerOnlyFileIsThisUsersOwn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "local-control-token")
	if err := os.WriteFile(path, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerOnlyFile(path, 64); err != nil {
		t.Fatalf("own 0600 file: %v", err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerOnlyFile(path, 64); err == nil {
		t.Fatal("a group-readable file was trusted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		t.Skip("another user's file and root's directory rules need root to set up")
	}
	if err := os.Chown(path, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerOnlyFile(path, 64); err == nil {
		t.Fatal("a 0600 file another user owns was trusted")
	}
	if err := os.Chown(path, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwnerOnlyFile(path, 64); err == nil {
		t.Fatal("root trusted a file in a world-writable directory")
	}
}
