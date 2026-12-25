package keyedlock

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyedLocksSerializeOneKeyAndForgetIt(t *testing.T) {
	testLocks(t, &Locks{}, 1)
}

func TestKeyedLocksWithSlotsBoundOneKey(t *testing.T) {
	testLocks(t, &Locks{Slots: 3}, 3)
}

func testLocks(t *testing.T, locks *Locks, want int32) {
	var inside, maximum int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := locks.Lock(t.Context(), "endpoint")
			if err != nil {
				t.Error(err)
				return
			}
			if n := atomic.AddInt32(&inside, 1); n > atomic.LoadInt32(&maximum) {
				atomic.StoreInt32(&maximum, n)
			}
			time.Sleep(2 * time.Millisecond)
			atomic.AddInt32(&inside, -1)
			unlock()
		}()
	}
	wg.Wait()
	if maximum != want {
		t.Fatalf("%d holders of one key at once, want %d", maximum, want)
	}
	if len(locks.locks) != 0 {
		t.Fatal("lock entries outlived their holders")
	}
}

// A waiter whose context ends leaves without keeping a reference to the key.
func TestLockHonorsCancellation(t *testing.T) {
	var locks Locks
	unlock, err := locks.Lock(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := locks.Lock(ctx, "key"); err == nil {
		t.Fatal("a canceled waiter got the lock")
	}
	locks.mu.Lock()
	refs := locks.locks["key"].refs
	locks.mu.Unlock()
	if refs != 1 {
		t.Fatalf("%d references after a canceled waiter left, want 1", refs)
	}
	unlock()
}
