//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// suppliedCopy is a real executable for this platform (the test binary) in a file the test user owns, and the
// source the caller would have verified for it.
func suppliedCopy(t *testing.T) (string, []byte, installsource.Source) {
	t.Helper()
	oldOwner := fileOwner
	fileOwner = -1 // the copy keeps the test's own owner (not root)
	t.Cleanup(func() { fileOwner = oldOwner })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pb-new")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil { // umask may have dropped bits; 0755 exactly
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return path, data, installsource.Source{Version: "dev-test", Platform: runtime.GOOS, Architecture: runtime.GOARCH, Distribution: installsource.Custom, SHA256: hex.EncodeToString(sum[:]), Length: int64(len(data))}
}

func TestCopySuppliedExecutableWritesTheVerifiedBytes(t *testing.T) {
	path, data, source := suppliedCopy(t)
	target := filepath.Join(t.TempDir(), "pb")
	if err := copySuppliedExecutable(path, os.Getuid(), source, target); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("target holds %d bytes, err %v", len(got), err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("target mode %v, err %v", info, err)
	}
}

// 2026-12-18 canaries: the root step read the whole pb into memory (io.ReadAll, ~2x the file while it grew), which
// stayed resident through the install's readiness wait, and two 512 MiB containers thrashed until the new service
// missed its 90 s. The copy streams: it allocates a small fraction of the file.
func TestCopySuppliedExecutableStreamsTheFile(t *testing.T) {
	path, data, source := suppliedCopy(t)
	target := filepath.Join(t.TempDir(), "pb")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := copySuppliedExecutable(path, os.Getuid(), source, target); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > uint64(len(data))/4 {
		t.Fatalf("copying a %d-byte pb allocated %d bytes: the file was held in memory", len(data), allocated)
	}
}

func TestCopySuppliedExecutableRefuses(t *testing.T) {
	var refused *SuppliedExecutableError
	t.Run("changed after the check", func(t *testing.T) {
		path, data, source := suppliedCopy(t)
		data[len(data)-1] ^= 0xff
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := copySuppliedExecutable(path, os.Getuid(), source, refusedTarget(t)); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("changed bytes accepted: %v", err)
		}
	})
	t.Run("changed after the check keeps the installed pb", func(t *testing.T) {
		path, data, source := suppliedCopy(t)
		target := filepath.Join(t.TempDir(), "pb")
		if err := os.WriteFile(target, []byte("installed pb"), 0o755); err != nil {
			t.Fatal(err)
		}
		// A byte appended and the length checked over it: only the digest at the end of the stream refuses it.
		if err := os.WriteFile(path, append(data, 0), 0o755); err != nil {
			t.Fatal(err)
		}
		source.Length = int64(len(data) + 1)
		if err := copySuppliedExecutable(path, os.Getuid(), source, target); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("changed file accepted: %v", err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "installed pb" {
			t.Fatalf("installed pb changed by a refused copy: %q, %v", got, err)
		}
		if entries, _ := os.ReadDir(filepath.Dir(target)); len(entries) != 1 {
			t.Fatalf("a refused copy left files beside the target: %v", entries)
		}
	})
	t.Run("link", func(t *testing.T) {
		path, _, source := suppliedCopy(t)
		link := filepath.Join(t.TempDir(), "pb-link")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		if err := copySuppliedExecutable(link, os.Getuid(), source, refusedTarget(t)); !errors.As(err, &refused) {
			t.Fatalf("link followed: %v", err)
		}
	})
	t.Run("writable by others", func(t *testing.T) {
		path, _, source := suppliedCopy(t)
		if err := os.Chmod(path, 0o775); err != nil {
			t.Fatal(err)
		}
		// Restored from 5de27f71b6 supplied_executable_unix_test.go (report §4 T2): the refusal must name
		// its fix (`chmod go-w <path>`) and the offending 0775 mode, not just refuse by type.
		err := copySuppliedExecutable(path, os.Getuid(), source, refusedTarget(t))
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "chmod go-w "+path) || !strings.Contains(err.Error(), "0775") {
			t.Fatalf("group-writable file accepted or refusal unnamed: %v", err)
		}
		err = CheckSuppliedExecutable(path, os.Getuid())
		if !errors.As(err, &refused) || !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "chmod go-w "+path) || !strings.Contains(err.Error(), "0775") {
			t.Fatalf("caller-side check accepted a group-writable file or refusal unnamed: %v", err)
		}
	})
	t.Run("owned by another user", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root's own files are always accepted")
		}
		path, _, source := suppliedCopy(t)
		if err := copySuppliedExecutable(path, os.Getuid()+1, source, refusedTarget(t)); !errors.As(err, &refused) {
			t.Fatalf("another user's file accepted: %v", err)
		}
	})
	t.Run("fifo does not hang", func(t *testing.T) {
		_, _, source := suppliedCopy(t)
		fifo := filepath.Join(t.TempDir(), "pb-fifo")
		if err := syscall.Mkfifo(fifo, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := copySuppliedExecutable(fifo, os.Getuid(), source, refusedTarget(t)); !errors.As(err, &refused) {
			t.Fatalf("fifo accepted: %v", err)
		}
	})
	t.Run("not a pb for this computer", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "pb-script")
		script := []byte("#!/bin/sh\necho new\n")
		if err := os.WriteFile(path, script, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(script)
		source := installsource.Source{SHA256: hex.EncodeToString(sum[:]), Length: int64(len(script))}
		if err := copySuppliedExecutable(path, os.Getuid(), source, refusedTarget(t)); err == nil {
			t.Fatal("a script was accepted as pb")
		}
	})
}

// refusedTarget is a target path a refused copy must never create.
func refusedTarget(t *testing.T) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "pb")
	t.Cleanup(func() {
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a refused copy left %s: %v", target, err)
		}
	})
	return target
}
