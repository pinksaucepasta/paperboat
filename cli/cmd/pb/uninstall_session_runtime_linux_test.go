//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// G-07 --user box: /tmp/paperboat-<uid>/paperboat-session-owner-u<uid>-<generation> survived uninstall.
func TestRemoveSessionOwnerRuntimeLeavesNoUserModeSocketDirectory(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("user-mode layout; root uses /run")
	}
	tmp, xdg := t.TempDir(), t.TempDir()
	fallback := filepath.Join(tmp, "paperboat-"+strconv.Itoa(uid))
	owned := "paperboat-session-owner-u" + strconv.Itoa(uid) + "-57080863c8935d2cda0b612388037733"
	for _, dir := range []string{filepath.Join(fallback, owned), filepath.Join(xdg, owned)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "control.sock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	foreign := filepath.Join(xdg, "paperboat-session-owner-u99999-x") // another user's name: not ours
	if err := os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(xdg, "keep-me")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	environ := func(key string) string {
		if key == "XDG_RUNTIME_DIR" {
			return xdg
		}
		return ""
	}
	if err := removeSessionOwnerRuntime(uid, environ, tmp); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{fallback, filepath.Join(xdg, owned)} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived uninstall: %v", gone, err)
		}
	}
	for _, kept := range []string{foreign, other} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("%s was removed: %v", kept, err)
		}
	}
}

func TestRemoveSessionOwnerRuntimeKeepsANonEmptyFallback(t *testing.T) {
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("user-mode layout")
	}
	tmp := t.TempDir()
	fallback := filepath.Join(tmp, "paperboat-"+strconv.Itoa(uid))
	if err := os.MkdirAll(filepath.Join(fallback, "user-file"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := removeSessionOwnerRuntime(uid, func(string) string { return "" }, tmp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(fallback, "user-file")); err != nil {
		t.Fatalf("foreign content removed: %v", err)
	}
}
