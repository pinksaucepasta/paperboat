//go:build !windows

package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An uninstall removes the file while it holds the lock: who waited gets the lock of the file that is there now, never one on a
// removed file beside which another could be locked.
func TestTheLockIsOnTheFileThatIsThere(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.lock")
	release, err := Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { _ = os.Remove(path); _ = release() })
	waiter, err := Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter() }()
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if second, err := Lock(short, path); err == nil {
		_ = second()
		t.Fatal("two hold the lock")
	}
}

// open() uses O_NOFOLLOW, so a planted lock symlink is refused instead of locking its target, and a
// held lock excludes a second holder until released.
func TestSuppliedOperationLockExcludesConcurrencyAndRejectsSymlink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "install.lock")
	release, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if second, err := Lock(short, path); err == nil {
		_ = second()
		t.Fatal("concurrent installation acquired lock")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("concurrent lock attempt = %v, want the bounded wait to expire while held", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	again, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatalf("exited caller left stale lock: %v", err)
	}
	if err := again(); err != nil {
		t.Fatal(err)
	}
	link := path + ".symlink"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	linkCtx, linkCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer linkCancel()
	if followed, err := Lock(linkCtx, link); err == nil {
		_ = followed()
		t.Fatal("followed lock symlink")
	}
	final, err := Lock(context.Background(), path)
	if err != nil {
		t.Fatalf("lock path was locked through the planted symlink: %v", err)
	}
	if err := final(); err != nil {
		t.Fatal(err)
	}
}
