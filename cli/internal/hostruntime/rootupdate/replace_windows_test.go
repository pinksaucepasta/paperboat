//go:build windows

package rootupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o755); err != nil {
		t.Fatal(err)
	}
}

func digestOf(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func TestWindowsInstallMovesRunningBinaryAsidePerVersion(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	writeFile(t, binary, "old")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(binary); string(got) != "new binary" {
		t.Fatalf("pb.exe = %q", got)
	}
	aside := filepath.Join(dir, "pb.old-2026.12.9.1.exe")
	if got, _ := os.ReadFile(aside); string(got) != "old" {
		t.Fatalf("aside = %q", got)
	}
	cleanupReplaced(binary)
	if _, err := os.Lstat(aside); !os.IsNotExist(err) {
		t.Fatalf("aside image not removed: %v", err)
	}
}

func TestWindowsAsideNameNeverOverwritesHeldImage(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	held := filepath.Join(dir, "pb.old-2026.12.9.1.exe")
	writeFile(t, held, "still running")
	// An open handle without FILE_SHARE_DELETE stands in for a sessions child running that image.
	handle, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	if got := asidePath(binary, "2026.12.9.1"); got == held {
		t.Fatalf("aside path %s would overwrite the held image", got)
	}
}

func TestWindowsInstallRefusesWrongDigest(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	writeFile(t, binary, "old")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	if err := installBinary(context.Background(), source, binary, 10, digestOf("other"), "2026.12.9.1"); err == nil {
		t.Fatal("installed a file with the wrong digest")
	}
	if got, _ := os.ReadFile(binary); string(got) != "old" {
		t.Fatalf("pb.exe = %q", got)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "pb.old-*.exe")); len(matches) != 0 {
		t.Fatal("moved the old binary aside before the new one was verified")
	}
}
