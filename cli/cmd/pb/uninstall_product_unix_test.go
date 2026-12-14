//go:build linux || darwin

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// `sudo pb uninstall` keeps the login user's HOME on macOS: the product step checked that home's .ssh for euid 0,
// which does not own it, and reported "remove installed Paperboat product" failed after everything was removed
// (Blacksmith macOS 26.3 runner). Root leaves the home alone; the login user's CleanUserHome removes the locks.
func TestRootProductRemovalLeavesTheLoginUsersHomeAlone(t *testing.T) {
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(home, ".ssh", ".paperboat-config.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := productEUID
	t.Cleanup(func() { productEUID = previous })
	productEUID = func() int { return 0 }
	if _, err := removePlatformProductInstallation(context.Background(), nil, nil, nil, io.Discard); err != nil {
		t.Fatalf("root product removal: %v", err)
	}
	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("root removed a file in the login user's home: %v", err)
	}
}
