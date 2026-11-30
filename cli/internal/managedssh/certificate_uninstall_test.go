package managedssh

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// pb uninstall left ~/.ssh/paperboat-managed-ssh-certs behind. It removes Paperboat's certificates and markers, and
// the directory unless the user put files of their own in it.
func TestUninstallManagedCertificatesRemovesTheCertificateDirectory(t *testing.T) {
	home := t.TempDir()
	directory := filepath.Dir(ManagedCertificatePath(home, "x"))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dev-cert.pub", "dev-used", "lab-cert.pub"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := UninstallManagedCertificates(home, uint32(os.Geteuid())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("certificate directory retained: %v", err)
	}
	if err := UninstallManagedCertificates(home, uint32(os.Geteuid())); err != nil {
		t.Fatalf("second uninstall: %v", err)
	}

	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(mine, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "dev-cert.pub"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UninstallManagedCertificates(home, uint32(os.Geteuid())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(mine); err != nil {
		t.Fatalf("the user's own file was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, "dev-cert.pub")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("certificate retained: %v", err)
	}
}
