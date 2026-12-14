//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// L15: a retiring worker's drain waits for its managed SSH bridges to finish instead of exiting under them, and
// still ends when its bound does.
func TestDrainWaitsForOpenSSHBridges(t *testing.T) {
	var open atomic.Int32
	open.Store(1)
	done := make(chan error, 1)
	go func() { done <- waitNoneOpen(context.Background(), func() int { return int(open.Load()) }) }()
	select {
	case err := <-done:
		t.Fatalf("drain ended with an SSH bridge open: %v", err)
	case <-time.After(600 * time.Millisecond):
	}
	open.Store(0)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drain did not end after the last SSH bridge closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := waitNoneOpen(ctx, func() int { return 1 }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded drain: err = %v, want the deadline", err)
	}
}
