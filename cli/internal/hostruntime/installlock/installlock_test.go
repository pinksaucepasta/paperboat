package installlock

import (
	"context"
	"errors"
	"testing"
	"time"
)

// One holder at a time: a second Try refuses at once, Wait refuses when its context ends and takes the lock as soon
// as the holder lets go, and a released lock is free again. The file lock the test sets directly (testDir) and the
// machine lock (installlock_unix_test.go, installlock_windows_test.go) share Try and Wait.
// Mutation that fails it: try reporting a held lock as taken.
func TestOneHolderAtATime(t *testing.T) {
	testDir = t.TempDir()
	t.Cleanup(func() { testDir = "" })
	release, err := Try()
	if err != nil {
		t.Fatal(err)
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
