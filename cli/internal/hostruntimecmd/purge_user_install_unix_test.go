//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// golden G-07 debian, non-root installs: `pb uninstall` as the user asked sudo (absent on stock debian) to purge a
// system runtime that a user-mode install never created, failed with "Could not remove /usr/bin/sudo", and kept the
// binary and the user's state. With nothing root-owned installed, the purge needs neither root nor sudo.
func TestPurgeOfAUserModeInstallNeedsNoSudo(t *testing.T) {
	if systemInstallationPresentFor(runtime.GOOS, os.Getuid()) {
		t.Skip("this machine has a system Paperboat installation for the test user")
	}
	// A non-root user on a machine without sudo, whatever user runs the suite: as root the skip was not taken and the
	// real /usr/bin/sudo re-ran this test binary as "__runtime-service purge" and waited on it (30 min hang).
	previous, previousRoot := sudoExecutable, runningAsRoot
	sudoExecutable, runningAsRoot = filepath.Join(t.TempDir(), "missing-sudo"), func() bool { return false }
	t.Cleanup(func() { sudoExecutable, runningAsRoot = previous, previousRoot })
	t.Setenv("PATH", t.TempDir()) // no sudo anywhere
	removed, err := runPurge(context.Background(), nil, nil, io.Discard, io.Discard)
	if err != nil || removed != nil {
		t.Fatalf("purge of a user-mode install = %v, %v; want nothing to do", removed, err)
	}
}

func TestSystemInstallationPresentSeesAnyOwnedSystemPath(t *testing.T) {
	root := t.TempDir()
	plan := unixPurgePlan{
		definitions:     []string{filepath.Join(root, "paperboat-hostd-u1001.service")},
		payloadPaths:    []string{filepath.Join(root, "libexec", "u1001")},
		definitionGlobs: []string{filepath.Join(root, "paperboat-*-u1001*")},
		payloadGlobs:    []string{filepath.Join(root, "state-*-u1001*")},
		metadata:        filepath.Join(root, "users", "u1001"), // the installer record
	}
	if systemInstallationPresent(plan) {
		t.Fatal("an empty machine reported a system installation")
	}
	for _, path := range []string{filepath.Join(root, "paperboat-session-owner-u1001-x.service"), filepath.Join(root, "state-updated-u1001"), filepath.Join(root, "users", "u1001")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if !systemInstallationPresent(plan) {
			t.Fatalf("%s was not seen", path)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
