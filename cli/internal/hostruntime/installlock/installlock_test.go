package installlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// holdLock points the lock at a fresh state root and takes it. Creating it needs an administrator on Windows (a
// Global object); every CI runner is one.
func holdLock(t *testing.T) func() error {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "state"), filepath.Join(root, "run")))
	release, err := Try()
	if errors.Is(err, os.ErrPermission) {
		t.Skip("this account may not create the install lock (Windows: a Global object needs an elevated process)")
	}
	if err != nil {
		t.Fatal(err)
	}
	return release
}

// One holder at a time: a second Try refuses at once, Wait refuses when its context ends and takes the lock as soon
// as the holder lets go, and a released lock is free again. The state root need not exist: a first install takes
// the lock before it creates the state directory, and uninstall removes that directory while holding it.
// Mutation that fails it: try returning a release function when flock/CreateMutex says the lock is held.
func TestOneHolderAtATime(t *testing.T) {
	release := holdLock(t)
	if _, err := os.Stat(statedir.Base()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lock needed the state root: %v", err)
	}
	if second, err := Try(); !errors.Is(err, ErrBusy) || second != nil {
		t.Fatalf("a second Try while the lock is held = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := Wait(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("Wait past its context = %v, want ErrBusy", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = release() })
	waiter, err := Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait after the holder let go = %v", err)
	}
	if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("Try while the waiter holds the lock = %v", err)
	}
	if err := waiter(); err != nil {
		t.Fatal(err)
	}
	again, err := Try()
	if err != nil {
		t.Fatalf("Try after every holder released = %v", err)
	}
	_ = again()
}
