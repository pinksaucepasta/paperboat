//go:build darwin || linux

package bootstrap

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEnrollmentTokenFileIsProtectedAndConsumed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment-token")
	const token = "ABCDEFGHJKLMNPQRSTUVWXYZ23"
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadEnrollmentTokenFile(path)
	if err != nil || got != token {
		t.Fatalf("ReadEnrollmentTokenFile() = %q, %v", got, err)
	}
	if err := ConsumeEnrollmentTokenFile(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("token file still exists: %v", err)
	}
}

// Who can read the token is the user's choice: a 0644 file of their own is read. A file others can change is not.
func TestEnrollmentTokenFileAcceptsReadableAndRejectsWritableByOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment-token")
	if err := os.WriteFile(path, []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEnrollmentTokenFile(path); err != nil {
		t.Fatalf("a 0644 token file of the user's own was refused: %v", err)
	}
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEnrollmentTokenFile(path); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "other accounts can change it") {
		t.Fatalf("a group-writable token file: %v", err)
	}
}

// Root through sudo reads only the caller's own token file, and never through a link.
func TestEnrollmentTokenFileUnderSudoMustBeTheCallersAndNoLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment-token")
	if err := os.WriteFile(path, []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := tokenEUID
	t.Cleanup(func() { tokenEUID = original })
	tokenEUID = func() int { return 0 }
	t.Setenv("SUDO_UID", strconv.Itoa(os.Getuid()+1))
	if _, err := ReadEnrollmentTokenFile(path); err == nil || !strings.Contains(err.Error(), "your own file") {
		t.Fatalf("another account's file under sudo: %v", err)
	}
	t.Setenv("SUDO_UID", strconv.Itoa(os.Getuid()))
	if _, err := ReadEnrollmentTokenFile(path); err != nil {
		t.Fatalf("the caller's own file under sudo: %v", err)
	}
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEnrollmentTokenFile(link); err == nil {
		t.Fatal("a link was followed")
	}
}
