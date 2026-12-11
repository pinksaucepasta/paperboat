//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
)

func covEnrollCopyTestBinary(t *testing.T, dst string) {
	t.Helper()
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dst, 0o755); err != nil {
		t.Fatal(err)
	}
}

// The installed CLI a fresh-enrollment resume runs is handed back only when it exists, is executable, and is a
// real binary for this platform: a missing one resumes with nothing, anything untrusted is refused.
func TestCovEnrollExistingFreshEnrollmentExecutable(t *testing.T) {
	original := installedCLIPath
	t.Cleanup(func() { installedCLIPath = original })
	dir := t.TempDir()

	t.Run("absent", func(t *testing.T) {
		installedCLIPath = filepath.Join(dir, "pb")
		path, err := existingFreshEnrollmentExecutable()
		if err != nil || path != "" {
			t.Fatalf("absent installed CLI: path=%q err=%v, want \"\", nil", path, err)
		}
	})

	t.Run("not executable", func(t *testing.T) {
		plain := filepath.Join(dir, "plain-pb")
		if err := os.WriteFile(plain, []byte("not a binary, just text padding padding padding"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(plain, 0o644); err != nil {
			t.Fatal(err)
		}
		installedCLIPath = plain
		path, err := existingFreshEnrollmentExecutable()
		if path != "" || err == nil || errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "not an executable file") {
			t.Fatalf("non-executable installed CLI: path=%q err=%v", path, err)
		}
	})

	t.Run("executable but not a binary", func(t *testing.T) {
		text := filepath.Join(dir, "text-pb")
		if err := os.WriteFile(text, []byte("#!/bin/sh\necho this is not a compiled binary at all\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(text, 0o755); err != nil {
			t.Fatal(err)
		}
		installedCLIPath = text
		path, err := existingFreshEnrollmentExecutable()
		if path != "" || !errors.Is(err, binarytarget.ErrInvalid) {
			t.Fatalf("script installed CLI: path=%q err=%v, want a refused binarytarget", path, err)
		}
	})

	t.Run("copy of the test binary", func(t *testing.T) {
		copyPath := filepath.Join(dir, "pb")
		covEnrollCopyTestBinary(t, copyPath)
		want, err := filepath.EvalSymlinks(copyPath)
		if err != nil {
			t.Fatal(err)
		}
		want = filepath.Clean(want)
		installedCLIPath = copyPath
		path, err := existingFreshEnrollmentExecutable()
		if err != nil || path != want {
			t.Fatalf("installed CLI copy: path=%q err=%v, want %q", path, err, want)
		}
	})
}
