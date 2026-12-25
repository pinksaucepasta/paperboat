//go:build linux || darwin

package machineguard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// prepareRoot makes the root once and loads the same one after a restart. It refuses state it cannot vouch for, and leaves it alone.
func TestPrepareRootKeepsOneRootAndRefusesUnsafeState(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned temporary guard state")
	}
	made := func(t *testing.T) (state, directory string, root []byte) {
		t.Helper()
		state = testStateDir(t)
		ca, err := prepareRoot(t.Context(), state)
		if err != nil {
			t.Fatal(err)
		}
		return state, filepath.Join(state, "certificates", localRootName), ca.CertPEM()
	}
	t.Run("a restart loads it", func(t *testing.T) {
		state, _, root := made(t)
		again, err := prepareRoot(t.Context(), state)
		if err != nil || !bytes.Equal(again.CertPEM(), root) {
			t.Fatalf("a restart replaced the root: %v", err)
		}
	})
	t.Run("symlinked directory", func(t *testing.T) {
		state, directory, _ := made(t)
		moved := filepath.Join(state, "moved")
		if err := errors.Join(os.Rename(directory, moved), os.Symlink(moved, directory)); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareRoot(t.Context(), state); err == nil {
			t.Fatal("followed a symlink")
		}
	})
	t.Run("certificate replaced by a directory", func(t *testing.T) {
		state, directory, _ := made(t)
		path := filepath.Join(directory, "rootCA.pem")
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareRoot(t.Context(), state); err == nil || !strings.Contains(err.Error(), "unsafe local browser CA state; preserved") {
			t.Fatalf("directory as rootCA.pem: %v", err)
		}
	})
	t.Run("key readable by others", func(t *testing.T) {
		state, directory, _ := made(t)
		path := filepath.Join(directory, "rootCA-key.pem")
		before, err := os.ReadFile(path)
		if err = errors.Join(err, os.Chmod(path, 0o644)); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareRoot(t.Context(), state); err == nil || !strings.Contains(err.Error(), "unsafe machine guard private key permissions; preserved") {
			t.Fatalf("world-readable key: %v", err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("key changed: %v", err)
		}
	})
}
