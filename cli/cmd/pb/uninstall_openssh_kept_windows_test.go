package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Paperboat installed OpenSSH at pairing: uninstall keeps it and says where; without the record it says nothing.
func TestUninstallSaysItKeptTheOpenSSHPaperboatInstalled(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "openssh-install.json")
	previous := keptOpenSSHRecord
	t.Cleanup(func() { keptOpenSSHRecord = previous })
	keptOpenSSHRecord = func() string { return record }
	if _, kept := platformKeptOpenSSH(); kept {
		t.Fatal("no record, yet OpenSSH reported kept")
	}
	if err := os.WriteFile(record, []byte(`{"schema":1,"version":"9.5.0.0","install_root":"C:\\Program Files\\OpenSSH","installed_at":"2026-12-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root, kept := platformKeptOpenSSH()
	if !kept || root != `C:\Program Files\OpenSSH` {
		t.Fatalf("kept = %v, root %q", kept, root)
	}
}
