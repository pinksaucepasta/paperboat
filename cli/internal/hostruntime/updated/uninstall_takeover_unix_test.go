//go:build darwin || linux

package updated

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// G-25: uninstall during the post-update health check must take over the
// helper that holds the activation lock, then own the lock itself.
func TestUninstallTakesOverActivationHelperHoldingLock(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected production state requires root; exercised by bounded root test executable")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	helper, err := unixActivationLock(root) // the health check holds the lock
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func(context.Context) error {
		stopped = true
		go func() { time.Sleep(300 * time.Millisecond); helper.Close() }() // helper exits after its job is retired
		return nil
	}
	lock, err := LockUnixActivationForUninstall(context.Background(), root, stop)
	if err != nil {
		t.Fatalf("uninstall during health check: %v", err)
	}
	if !stopped {
		t.Fatal("helper was not stopped before uninstall took the lock")
	}
	if other, err := unixActivationLock(root); !errors.Is(err, ErrActivationPending) {
		if other != nil {
			other.Close()
		}
		t.Fatalf("uninstall does not own the lock: %v", err)
	}
	lock.Close()
}

func TestUninstallLockFailsWhenHelperCannotBeStopped(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected production state requires root; exercised by bounded root test executable")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	helper, err := unixActivationLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer helper.Close()
	stopErr := errors.New("stop failed")
	if _, err := LockUnixActivationForUninstall(context.Background(), root, func(context.Context) error { return stopErr }); !errors.Is(err, stopErr) || !errors.Is(err, ErrActivationPending) {
		t.Fatalf("stop failure not reported: %v", err)
	}
	previous := uninstallLockWait
	uninstallLockWait = 500 * time.Millisecond
	defer func() { uninstallLockWait = previous }()
	if _, err := LockUnixActivationForUninstall(context.Background(), root, func(context.Context) error { return nil }); !errors.Is(err, ErrActivationPending) {
		t.Fatalf("lock still held must fail bounded: %v", err)
	}
}
