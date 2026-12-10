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

// Restored from main 15fc66e584 TestSuppliedOperationLockExcludesConcurrencyAndRejectsSymlink
// (hostinstall/supplied_unix_test.go) onto filelock.Lock, successor of the supplied-operation lock:
// open() at filelock_unix.go:11 opens with O_NOFOLLOW, so a planted lock symlink is refused instead of
// locking its target, and a held lock excludes a second holder until released.
// Mutation that fails it: dropping syscall.O_NOFOLLOW from open() follows the planted symlink.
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
