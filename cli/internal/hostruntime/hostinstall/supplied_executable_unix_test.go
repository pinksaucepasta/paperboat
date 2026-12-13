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

func TestReadSuppliedExecutableReturnsTheVerifiedBytes(t *testing.T) {
	path, data, source := suppliedCopy(t)
	got, err := readSuppliedExecutable(path, os.Getuid(), source)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, err %v", len(got), err)
	}
}

func TestReadSuppliedExecutableRefuses(t *testing.T) {
	var refused *SuppliedExecutableError
	t.Run("changed after the check", func(t *testing.T) {
		path, data, source := suppliedCopy(t)
		data[len(data)-1] ^= 0xff
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := readSuppliedExecutable(path, os.Getuid(), source); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("changed bytes accepted: %v", err)
		}
	})
	t.Run("link", func(t *testing.T) {
		path, _, source := suppliedCopy(t)
		link := filepath.Join(t.TempDir(), "pb-link")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
		if _, err := readSuppliedExecutable(link, os.Getuid(), source); !errors.As(err, &refused) {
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
		_, err := readSuppliedExecutable(path, os.Getuid(), source)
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
		if _, err := readSuppliedExecutable(path, os.Getuid()+1, source); !errors.As(err, &refused) {
			t.Fatalf("another user's file accepted: %v", err)
		}
	})
	t.Run("fifo does not hang", func(t *testing.T) {
		_, _, source := suppliedCopy(t)
		fifo := filepath.Join(t.TempDir(), "pb-fifo")
		if err := syscall.Mkfifo(fifo, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := readSuppliedExecutable(fifo, os.Getuid(), source); !errors.As(err, &refused) {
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
		if _, err := readSuppliedExecutable(path, os.Getuid(), source); err == nil {
			t.Fatal("a script was accepted as pb")
		}
	})
}
