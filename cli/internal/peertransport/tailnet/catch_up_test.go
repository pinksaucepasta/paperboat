package tailnet

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// catchUpFixture is an authority holding one peer and a server that revoked it (or is down).
func catchUpFixture(t *testing.T) (a *Authority, client networkAPIFunc, calls *atomic.Int32, down *atomic.Bool, held func() bool) {
	a, c, signer, _ := networkTestAuthority(t)
	c = untilReplaced(c)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	calls, down = &atomic.Int32{}, &atomic.Bool{}
	client = networkAPIFunc{configuration: func(ctx context.Context, _ string) (string, error) {
		n := calls.Add(1)
		if down.Load() {
			reached(ctx)
			return "", errors.New("paperboat unreachable")
		}
		next := untilReplaced(c)
		next.Generation += uint64(n)
		next.Peers = nil
		return networkToken(t, signer, next), nil
	}}
	peer := c.Peers[0].Identity.EndpointID
	return a, client, calls, down, func() bool { _, err := a.Peer(peer); return err == nil }
}

// e2e-multi 2026-12-22, "exec reached the revoked machine": the revocation was announced (or its announcement lost with
// the killed server) but the renewal was still spaced out, and the exec started on the old authority. A stream now
// applies the announced change first, once.
func TestCatchUpAppliesAnAnnouncedRevocationBeforeTheNextStream(t *testing.T) {
	a, client, calls, _, held := catchUpFixture(t)
	a.CatchUp(t.Context(), client, true)
	if calls.Load() != 0 || !held() {
		t.Fatalf("a stream with nothing announced asked Paperboat %d times (peer held: %t)", calls.Load(), held())
	}
	a.ChangeAnnounced()
	// A request in the clock tick of the announcement does not count as after it, and Windows' ticks are long.
	for announced := time.Now(); !time.Now().After(announced); {
		time.Sleep(time.Millisecond)
	}
	a.CatchUp(t.Context(), client, true)
	if held() {
		t.Fatal("a stream would start on authority older than the announced revocation")
	}
	a.CatchUp(t.Context(), client, true)
	if calls.Load() != 1 {
		t.Fatalf("%d requests for one announcement, want 1", calls.Load())
	}
}

// With the event stream broken a revocation cannot be announced, so a stream asks; an outage keeps the held authority
// (offline until revoked) and only the first stream waits for it.
func TestCatchUpWithoutTheEventStreamAsksUnlessPaperboatIsDown(t *testing.T) {
	a, client, calls, down, held := catchUpFixture(t)
	down.Store(true)
	for range 3 {
		a.CatchUp(t.Context(), client, false)
	}
	if calls.Load() != 1 || !held() {
		t.Fatalf("outage: %d requests (want 1), peer held: %t", calls.Load(), held())
	}
	down.Store(false)
	a.ChangeAnnounced() // the stream is back and wakes every consumer
	a.CatchUp(t.Context(), client, true)
	if held() {
		t.Fatal("the revocation made during the outage was not applied")
	}

	a, client, _, _, held = catchUpFixture(t)
	a.CatchUp(t.Context(), client, false)
	if held() {
		t.Fatal("a machine that hears no events started a stream on unconfirmed authority")
	}
}

// Renewals that failed during an outage back off to about a minute and a half; the announcement after it proves the
// server answers again and must not wait that out.
func TestAnnouncedChangeEndsTheRenewalBackoff(t *testing.T) {
	useBudget(t, &tokenBucket{refill: time.Millisecond, burst: 2})
	for name, request := range map[string]func(*Authority){"host": (*Authority).RequestUrgentRefresh, "client": (*Authority).RequestRefresh} {
		t.Run(name, func(t *testing.T) {
			a, client, calls, down, held := catchUpFixture(t)
			down.Store(true)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx, client) }()
			defer func() { cancel(); <-done }()
			waitFor(t, 20*time.Second, "backoff of 4-12 s", func() bool { return calls.Load() >= 4 })
			down.Store(false)
			a.ChangeAnnounced()
			request(a)
			waitFor(t, 3*time.Second, "revocation applied", func() bool { return !held() })
		})
	}
}
