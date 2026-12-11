package statedir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// covR3win10Base points statedir at a fresh temporary base without elevation:
// UserDirEnsure only needs the user directory to exist (Ensure, the privileged
// step, is what sets its DACL).
func covR3win10Base(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	base := filepath.Join(dir, "state")
	t.Cleanup(SetBaseForTest(base, filepath.Join(dir, "run")))
	return base
}

func covR3win10RequireDir(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%s is not a plain directory (mode %v)", path, info.Mode())
	}
}

// Mutation: ensure_windows.go:68 dropping the ErrExist tolerance must fail the
// second call; recreating or clearing config must fail the sentinel check.
func TestCovR3Win10UserDirEnsureCreatesSubdirsIdempotently(t *testing.T) {
	covR3win10Base(t)
	if err := os.MkdirAll(UserDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := UserDirEnsure(); err != nil {
		t.Fatalf("UserDirEnsure on a fresh user directory: %v", err)
	}
	for _, path := range []string{ConfigDir(), RuntimeDir(), LogDir()} {
		covR3win10RequireDir(t, path)
	}
	sentinel := filepath.Join(ConfigDir(), "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UserDirEnsure(); err != nil {
		t.Fatalf("second UserDirEnsure (idempotent): %v", err)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "keep-me" {
		t.Fatalf("existing config file after re-ensure: %q, %v", data, err)
	}
}

// Mutation: ensure_windows.go:63-65 / :75-77 dropping the not-a-directory
// refusal (or the Lstat at :71) must fail these subtests: the blocking file or
// link target would be followed, altered, or skipped past.
func TestCovR3Win10UserDirEnsureRefusesFileAndLinkInPlace(t *testing.T) {
	t.Run("file in place of user", func(t *testing.T) {
		base := covR3win10Base(t)
		path := filepath.Join(base, "user")
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := UserDirEnsure()
		if err == nil || !strings.Contains(err.Error(), "is not a directory") {
			t.Fatalf("UserDirEnsure accepted a file in place of user: %v", err)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != "not-a-dir" {
			t.Fatalf("the blocking file was altered: %q, %v", data, readErr)
		}
	})

	t.Run("file in place of config", func(t *testing.T) {
		covR3win10Base(t)
		if err := os.MkdirAll(UserDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(UserDir(), "config")
		if err := os.WriteFile(path, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := UserDirEnsure()
		if err == nil || !strings.Contains(err.Error(), "is not a directory (a link or a file is in its place)") {
			t.Fatalf("UserDirEnsure accepted a file in place of config: %v", err)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != "keep-me" {
			t.Fatalf("the blocking file was altered: %q, %v", data, readErr)
		}
		for _, later := range []string{RuntimeDir(), LogDir()} {
			if _, statErr := os.Lstat(later); !os.IsNotExist(statErr) {
				t.Fatalf("UserDirEnsure continued past the refusal and created %s (stat err %v)", later, statErr)
			}
		}
	})

	t.Run("link in place of config", func(t *testing.T) {
		covR3win10Base(t)
		if err := os.MkdirAll(UserDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		elsewhere := t.TempDir()
		sentinel := filepath.Join(elsewhere, "sentinel.txt")
		if err := os.WriteFile(sentinel, []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(UserDir(), "config")); err != nil {
			t.Skip("needs an elevated process to create a link")
		}
		err := UserDirEnsure()
		if err == nil || !strings.Contains(err.Error(), "is not a directory (a link or a file is in its place)") {
			t.Fatalf("UserDirEnsure followed a link in place of config: %v", err)
		}
		entries, readErr := os.ReadDir(elsewhere)
		if readErr != nil || len(entries) != 1 || entries[0].Name() != "sentinel.txt" {
			t.Fatalf("UserDirEnsure wrote through the link: entries=%v err=%v", entries, readErr)
		}
		data, readErr := os.ReadFile(sentinel)
		if readErr != nil || string(data) != "outside" {
			t.Fatalf("the link target was altered: %q, %v", data, readErr)
		}
	})

	t.Run("missing user directory", func(t *testing.T) {
		base := covR3win10Base(t)
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		err := UserDirEnsure()
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("UserDirEnsure without a user directory: %v", err)
		}
		if _, statErr := os.Lstat(filepath.Join(base, "user")); !os.IsNotExist(statErr) {
			t.Fatalf("UserDirEnsure created the missing user directory anyway: %v", statErr)
		}
	})
}
