//go:build windows

package updated

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

func staleCandidateTarget(t *testing.T) (string, []byte, workerupdate.ComponentTarget) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return exe, raw, workerupdate.ComponentTarget{SHA256: hex.EncodeToString(sum[:]), Length: int64(len(raw)), Platform: "windows", Architecture: runtime.GOARCH}
}

// G-25 Windows: a leftover versions\<candidate>\pb.exe from another build of the same version made every
// `pb update download` fail with a bare "invalid Windows activation transaction".
func TestDiscardStaleWindowsCandidateRemovesMismatchedFile(t *testing.T) {
	_, raw, target := staleCandidateTarget(t)
	destination := filepath.Join(t.TempDir(), "pb.exe")
	stale := append([]byte(nil), raw...)
	stale[len(stale)-1] ^= 0xff
	if err := os.WriteFile(destination, stale, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := discardStaleWindowsCandidate(destination, target); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale candidate still present: %v", err)
	}
}

func TestDiscardStaleWindowsCandidateKeepsMatchingFile(t *testing.T) {
	_, raw, target := staleCandidateTarget(t)
	destination := filepath.Join(t.TempDir(), "pb.exe")
	if err := os.WriteFile(destination, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := discardStaleWindowsCandidate(destination, target); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if !matchesWindowsComponent(destination, target) {
		t.Fatal("matching candidate was changed or removed")
	}
}

func TestDiscardStaleWindowsCandidateMissingAndDirectory(t *testing.T) {
	_, _, target := staleCandidateTarget(t)
	dir := t.TempDir()
	if err := discardStaleWindowsCandidate(filepath.Join(dir, "absent.exe"), target); err != nil {
		t.Fatalf("missing path: %v", err)
	}
	directory := filepath.Join(dir, "pb.exe")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := discardStaleWindowsCandidate(directory, target); !errors.Is(err, errInvalidWindowsActivation) {
		t.Fatalf("directory candidate: got %v, want errInvalidWindowsActivation", err)
	}
	if _, err := os.Stat(directory); err != nil {
		t.Fatalf("directory removed: %v", err)
	}
}
