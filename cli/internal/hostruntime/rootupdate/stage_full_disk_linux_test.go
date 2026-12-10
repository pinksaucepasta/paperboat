//go:build linux

package rootupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// F14-03 (restored from main's TestStageBinaryOnAFullDiskIsRefusedAndKeepsThePreviousBinary): staging an update on a
// really full filesystem (kernel ENOSPC on a tiny tmpfs, no write seam) is refused as the disk's fault, not an
// invalid release; the installed binary beside it is byte-for-byte untouched and no partial staging file remains.
func TestStagingOnAFullDiskIsRefusedAndKeepsTheInstalledBinary(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting a small filesystem requires root")
	}
	mount := t.TempDir()
	if err := syscall.Mount("tmpfs", mount, "tmpfs", 0, "size=64k"); err != nil {
		t.Skipf("cannot mount a tmpfs here: %v", err)
	}
	t.Cleanup(func() {
		if err := syscall.Unmount(mount, 0); err != nil {
			t.Errorf("unmounting the small filesystem: %v", err)
		}
	})
	dir := filepath.Join(mount, "bin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	previous := bytes.Repeat([]byte("previous"), 4)
	binary := filepath.Join(dir, "pb")
	if err := os.WriteFile(binary, previous, 0o755); err != nil {
		t.Fatal(err)
	}
	ballast, err := os.Create(filepath.Join(mount, "ballast"))
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte{1}, 4096)
	for {
		if _, err := ballast.Write(chunk); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("filling the filesystem: %v", err)
			}
			break
		}
	}
	if err := ballast.Close(); err != nil {
		t.Fatal(err)
	}

	data := bytes.Repeat([]byte("new binary bytes"), 4096) // 64 KiB: more than the full filesystem holds
	sum := sha256.Sum256(data)
	release := Release{Version: newVersion, SHA256: hex.EncodeToString(sum[:]), Length: int64(len(data))}
	u := &Updater{deps: Deps{
		Validate: func(string, string, string) error { return nil },
		Verify:   func(context.Context, string, Release) error { return nil },
	}}
	fetch := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	staged, err := u.stage(context.Background(), fetch, release, dir)
	if err == nil || !errors.Is(err, syscall.ENOSPC) || errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("staging on a full disk = %q, %v; want the disk's ENOSPC, not an invalid release", staged, err)
	}
	if got, readErr := os.ReadFile(binary); readErr != nil || !bytes.Equal(got, previous) {
		t.Fatalf("the installed binary changed after a refused staging: %v", readErr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".pb.new-") {
			t.Fatalf("partial staging file %s left behind", entry.Name())
		}
	}
}
