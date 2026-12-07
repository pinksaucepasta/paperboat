//go:build darwin || linux

package hostinstall

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
)

// `sudo -H pb pair` kept the image's XDG_CONFIG_HOME=/home/runner/.config, so root's sign-in landed in that user's
// home while root's daemon read /root/.config and waited for enrollment forever.
func TestSudoDropsTheCallersDirectories(t *testing.T) {
	originalEUID, originalUID, originalHome, originalOperator := sudoEffectiveUID, sudoDirectoryUID, sudoRootDirectory, loadRecordedOperator
	t.Cleanup(func() {
		sudoEffectiveUID, sudoDirectoryUID, sudoRootDirectory, loadRecordedOperator = originalEUID, originalUID, originalHome, originalOperator
	})
	t.Cleanup(xdg.Reload) // registered before t.Setenv, so it runs after the environment is back
	caller := t.TempDir()
	// The test's own files stand for "another account's": root is a uid that owns none of them.
	sudoEffectiveUID, sudoDirectoryUID = func() int { return 0 }, os.Getuid()+1
	sudoRootDirectory = func() (string, error) { return "/var/empty", nil }
	loadRecordedOperator = func() (Request, error) { return Request{}, os.ErrNotExist }
	set := func() {
		t.Setenv("SUDO_UID", "1000")
		t.Setenv("HOME", caller)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(caller, ".config"))
		t.Setenv("XDG_STATE_HOME", "")
	}

	set()
	UseOwnDirectoriesUnderSudo()
	if value, present := os.LookupEnv("XDG_CONFIG_HOME"); present || os.Getenv("HOME") != "/var/empty" {
		t.Fatalf("HOME=%q XDG_CONFIG_HOME=%q", os.Getenv("HOME"), value)
	}

	// Another account is the operator: root's read-only commands keep following the HOME sudo kept.
	set()
	loadRecordedOperator = func() (Request, error) { return Request{UID: 1000}, nil }
	UseOwnDirectoriesUnderSudo()
	if os.Getenv("HOME") != caller || os.Getenv("XDG_CONFIG_HOME") != "" {
		t.Fatalf("HOME=%q XDG_CONFIG_HOME=%q", os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"))
	}

	// Without sudo (a service, a container, a root login) the environment is what it says.
	set()
	t.Setenv("SUDO_UID", "")
	UseOwnDirectoriesUnderSudo()
	if os.Getenv("XDG_CONFIG_HOME") != filepath.Join(caller, ".config") {
		t.Fatalf("environment changed without sudo: %q", os.Getenv("XDG_CONFIG_HOME"))
	}
}
