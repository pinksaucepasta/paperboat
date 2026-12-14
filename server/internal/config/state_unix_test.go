//go:build unix

package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStateDirectoryRefusesFIFOOversizeAndTrailingSlashSymlink(t *testing.T) {
	root := t.TempDir()
	env := func(dir string) map[string]string {
		return map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_STATE_DIRECTORY": dir}
	}
	dir := filepath.Join(root, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(t, env(link+"/")); err == nil || !strings.Contains(err.Error(), "real directory") {
		t.Fatalf("a symlinked state directory with a trailing slash was accepted: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "encryption_key"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := loadState(t, env(dir)); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO was accepted as a key file")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a planted FIFO hung the start")
	}
	if err := os.Remove(filepath.Join(dir, "encryption_key")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "encryption_key"), make([]byte, maxStateFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(t, env(dir)); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("an oversized key file was accepted: %v", err)
	}
}
