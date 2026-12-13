//go:build windows

package hostinstall

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// RestoreWindowsUserDir undoes ParkWindowsUserDir when set-user could not record the new account: the parked
// tree must go back to user\ intact and by rename, never replacing a fresh user\; a junction at the parked
// path is refused; nothing parked is not an error and creates nothing.
func TestCovR3Win05RestoreWindowsUserDirPutsTheParkedTreeBack(t *testing.T) {
	t.Run("nothing parked is not an error and creates no user", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := RestoreWindowsUserDir(); err != nil {
			t.Fatalf("nothing parked: %v", err)
		}
		if _, err := os.Lstat(statedir.UserDir()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a user\\ appeared although nothing was parked: %v", err)
		}
	})

	t.Run("parked tree goes back intact", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		parked := filepath.Join(statedir.RootDir(), "parked", "user")
		if err := os.MkdirAll(parked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parked, "note.txt"), []byte("parked-note"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := RestoreWindowsUserDir(); err != nil {
			t.Fatalf("restoring the parked tree: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(statedir.UserDir(), "note.txt")); err != nil || string(body) != "parked-note" {
			t.Fatalf("restored note = %q (%v), want the parked tree back intact", body, err)
		}
		if _, err := os.Lstat(parked); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("root\\parked\\user is still there after the restore: %v", err)
		}
	})

	t.Run("junction at the parked path is refused and left in place", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		parked := filepath.Join(statedir.RootDir(), "parked", "user")
		if err := os.MkdirAll(filepath.Dir(parked), 0o700); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		keep := filepath.Join(target, "keep.txt")
		if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("cmd", "/c", "mklink", "/J", parked, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, output)
		}
		t.Cleanup(func() { _ = os.Remove(parked) })

		err := RestoreWindowsUserDir()
		if err == nil {
			t.Fatal("a junction at root\\parked\\user was restored as user\\")
		}
		if !strings.Contains(err.Error(), "is not a plain directory; it is left in place") || !strings.Contains(err.Error(), parked) {
			t.Fatalf("err = %v, want the not-a-plain-directory refusal naming %q", err, parked)
		}
		if !isReparsePoint(parked) {
			t.Fatal("the refused junction was moved or removed")
		}
		if _, err := os.Lstat(statedir.UserDir()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a user\\ appeared from a refused junction restore: %v", err)
		}
		if body, readErr := os.ReadFile(keep); readErr != nil || string(body) != "keep" {
			t.Fatalf("the junction target changed: %q %v", body, readErr)
		}
	})

	t.Run("fresh user directory is never replaced", func(t *testing.T) {
		t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
		parked := filepath.Join(statedir.RootDir(), "parked", "user")
		if err := os.MkdirAll(parked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parked, "note.txt"), []byte("parked-note"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(statedir.UserDir(), 0o700); err != nil { // the new account's fresh, still empty user\
			t.Fatal(err)
		}

		if err := RestoreWindowsUserDir(); err == nil {
			t.Fatal("the parked tree replaced a fresh user\\")
		}
		if body, err := os.ReadFile(filepath.Join(parked, "note.txt")); err != nil || string(body) != "parked-note" {
			t.Fatalf("parked note after the refused restore = %q (%v), want the parked tree kept", body, err)
		}
		entries, err := os.ReadDir(statedir.UserDir())
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("the fresh user\\ gained the parked tree's contents: %v", entries)
		}
	})
}
