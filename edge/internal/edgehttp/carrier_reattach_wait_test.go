package edgehttp

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestLostCarriersWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &lostCarriers{now: func() time.Time { return now }}
	if l.recent("a") {
		t.Fatal("unmarked key is recent")
	}
	l.mark("a")
	if !l.recent("a") {
		t.Fatal("just-marked key is not recent")
	}
	now = now.Add(carrierReattachWindow + time.Second)
	if l.recent("a") {
		t.Fatal("key past the window is still recent")
	}
	if !l.within("a", carrierDetachedWindow) {
		t.Fatal("key within the detached window was forgotten")
	}
	now = now.Add(carrierDetachedWindow)
	if l.within("a", carrierDetachedWindow) || len(l.at) != 0 {
		t.Fatal("key past the detached window is kept")
	}
	var nilSet *lostCarriers
	nilSet.mark("x")
	if nilSet.recent("x") {
		t.Fatal("nil set reports recent")
	}
}

func TestLostCarriersBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &lostCarriers{now: func() time.Time { return now }}
	for i := 0; i < lostCarriersMax+10; i++ {
		l.mark(string(rune(i + 1)))
	}
	if len(l.at) > lostCarriersMax {
		t.Fatalf("set grew to %d", len(l.at))
	}
	now = now.Add(carrierDetachedWindow + time.Second)
	l.mark("fresh")
	if !l.recent("fresh") || len(l.at) != 1 {
		t.Fatalf("expired entries not pruned: %d", len(l.at))
	}
}

func TestAwaitCarrierReturnsOnReattach(t *testing.T) {
	var calls atomic.Int32
	start := time.Now()
	ok := awaitCarrier(context.Background(), carrierReattachWait, func() bool { return calls.Add(1) >= 3 })
	if !ok || time.Since(start) > 2*time.Second {
		t.Fatalf("ok=%v after %s", ok, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if awaitCarrier(ctx, carrierReattachWait, func() bool { return false }) {
		t.Fatal("cancelled wait reported a carrier")
	}
	if awaitCarrier(context.Background(), 120*time.Millisecond, func() bool { return false }) {
		t.Fatal("expired wait reported a carrier")
	}
}
