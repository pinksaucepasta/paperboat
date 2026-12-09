//go:build windows

package rootupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsInstallMovesRunningBinaryAside(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	if err := os.WriteFile(binary, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "new.exe")
	data := []byte("new binary")
	if err := os.WriteFile(source, data, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if err := installBinary(source, binary, int64(len(data)), hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(binary); string(got) != "new binary" {
		t.Fatalf("pb.exe = %q", got)
	}
	if got, _ := os.ReadFile(oldBinary(binary)); string(got) != "old" {
		t.Fatalf("pb.old.exe = %q", got)
	}
	cleanupReplaced(binary)
	if _, err := os.Lstat(oldBinary(binary)); !os.IsNotExist(err) {
		t.Fatalf("pb.old.exe not removed: %v", err)
	}
}

func TestWindowsInstallRefusesWrongDigest(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	if err := os.WriteFile(binary, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "new.exe")
	if err := os.WriteFile(source, []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(source, binary, 10, "00"); err == nil {
		t.Fatal("installed a file with the wrong digest")
	}
	if got, _ := os.ReadFile(binary); string(got) != "old" {
		t.Fatalf("pb.exe = %q", got)
	}
	if _, err := os.Lstat(oldBinary(binary)); !os.IsNotExist(err) {
		t.Fatal("moved the old binary aside before the new one was verified")
	}
}
