//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// What the runtime publishes (its descriptor, control token) is trusted only from a 0600 file this user owns; for
// root, only from a directory no other user can write to. A file the user passes keeps the 0600 check alone, so
// root may pass another user's file or a mktemp file in /tmp.
func TestOwnerOnlyFileIsThisUsersOwn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "local-control-token")
	if err := os.WriteFile(path, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(string, int64) ([]byte, error){"runtime state": readRuntimeStateFile, "user-passed": readOwnerOnlyFile} {
		if _, err := read(path, 64); err != nil {
			t.Fatalf("%s: own 0600 file: %v", name, err)
		}
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, err := read(path, 64); err == nil {
			t.Fatalf("%s: a group-readable file was trusted", name)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if os.Geteuid() != 0 {
		t.Skip("another user's file and root's directory rules need root to set up")
	}
	if err := os.Chown(path, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := readRuntimeStateFile(path, 64); err == nil {
		t.Fatal("runtime state: a 0600 file another user owns was trusted")
	}
	if _, err := readOwnerOnlyFile(path, 64); err != nil {
		t.Fatalf("user-passed: root could not read another user's 0600 file: %v", err)
	}
	if err := os.Chown(path, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777|os.ModeSticky); err != nil { // like /tmp
		t.Fatal(err)
	}
	if _, err := readRuntimeStateFile(path, 64); err == nil {
		t.Fatal("runtime state: root trusted a file in a world-writable directory")
	}
	if _, err := readOwnerOnlyFile(path, 64); err != nil {
		t.Fatalf("user-passed: root could not read its 0600 file in a /tmp-like directory: %v", err)
	}
}
