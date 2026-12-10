//go:build windows

package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// holdOpen opens path without FILE_SHARE_DELETE, as a process still running an image does: Windows refuses to move it
// until the handle closes.
func holdOpen(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

// The old pb.exe is still releasing when the update swaps: the move retries and completes once it is released.
func TestWindowsInstallWaitsForALockedBinaryToBeReleased(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	writeFile(t, binary, "old")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	handle := holdOpen(t, binary)
	released := make(chan struct{})
	go func() {
		time.Sleep(500 * time.Millisecond) // several retries
		windows.CloseHandle(handle)
		close(released)
	}()
	t.Cleanup(func() { <-released })
	if err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1"); err != nil {
		t.Fatalf("install after the lock was released: %v", err)
	}
	if got, _ := os.ReadFile(binary); string(got) != "new binary" {
		t.Fatalf("pb.exe = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "pb.old-2026.12.9.1.exe")); string(got) != "old" {
		t.Fatalf("aside = %q", got)
	}
}

// A pb.exe that is never released fails the swap after the bound, says what to do, and leaves the old pb.exe in place.
func TestWindowsInstallGivesUpOnABinaryThatStaysLocked(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "pb.exe")
	writeFile(t, binary, "old")
	source := filepath.Join(t.TempDir(), "new.exe")
	writeFile(t, source, "new binary")
	handle := holdOpen(t, binary)
	defer windows.CloseHandle(handle)
	started := time.Now()
	err := installBinary(context.Background(), source, binary, 10, digestOf("new binary"), "2026.12.9.1")
	if err == nil || !fileInUse(err) || !strings.Contains(err.Error(), "close programs using pb") {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed < lockRetryLimit || elapsed > lockRetryLimit+3*time.Second {
		t.Fatalf("gave up after %s, want about %s", elapsed, lockRetryLimit)
	}
	if got, _ := os.ReadFile(binary); string(got) != "old" {
		t.Fatalf("pb.exe = %q", got)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*")); len(matches) != 1 {
		t.Fatalf("files beside pb.exe = %v, want only pb.exe", matches)
	}
}

// A move that fails for any other reason is not retried.
func TestWindowsMoveDoesNotRetryOtherErrors(t *testing.T) {
	original := moveFileEx
	t.Cleanup(func() { moveFileEx = original })
	calls := 0
	moveFileEx = func(*uint16, *uint16, uint32) error { calls++; return windows.ERROR_INVALID_NAME }
	dir := t.TempDir()
	err := moveFile(context.Background(), filepath.Join(dir, "pb.exe"), filepath.Join(dir, "pb.old.exe"))
	if !errors.Is(err, windows.ERROR_INVALID_NAME) || calls != 1 {
		t.Fatalf("err = %v after %d calls, want ERROR_INVALID_NAME after 1", err, calls)
	}
}
