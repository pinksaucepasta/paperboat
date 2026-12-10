package native

import (
	"context"
	"testing"
	"time"
)

// Review of d9c5c62db/66df74a4f: the window opened when the mark was consumed, but the handshake starts only after
// PrepareRegional (up to 5 s), the carrier dial and lease waits, so on a cold relay it expired first; it was a hard
// 3 s although the commit said "until one succeeds"; and marks and measurements never expired.
func TestRestartTrackerWindowStartsAtTheFirstHandshakeAndLastsUntilOneSucceeds(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var r restartTracker
	r.succeeded("p", 47*time.Millisecond, t0)
	r.markClosed("p", t0)
	if !r.consume("p", t0) {
		t.Fatal("a fresh mark was not consumed")
	}
	// A cold relay: PrepareRegional and the lease took 6 s before the first handshake. The window starts now.
	if got := r.wait("p", false, t0.Add(6*time.Second)); got != restartHandshake(47*time.Millisecond) {
		t.Fatalf("first handshake after the mark got %v, want the short wait", got)
	}
	r.failed("p", restartHandshake(47*time.Millisecond), t0.Add(8800*time.Millisecond)) // a short handshake failed 2.8 s in: the window moves out
	if got := r.wait("p", false, t0.Add(11*time.Second)); got == 0 {
		t.Fatal("a failed short handshake did not extend the window")
	}
	// Failures cannot extend it past restartQuickMax from its start.
	for at := 12 * time.Second; at < 30*time.Second; at += 2 * time.Second {
		r.failed("p", restartHandshake(47*time.Millisecond), t0.Add(at))
	}
	if got := r.wait("p", false, t0.Add(6*time.Second+restartQuickMax+time.Millisecond)); got != 0 {
		t.Fatalf("window outlived restartQuickMax: %v", got)
	}
	// A new restart; one success ends the window at once.
	r.markClosed("p", t0.Add(time.Minute))
	r.consume("p", t0.Add(time.Minute))
	r.wait("p", false, t0.Add(time.Minute))
	r.succeeded("p", 50*time.Millisecond, t0.Add(time.Minute+time.Second))
	if got := r.wait("p", false, t0.Add(time.Minute+2*time.Second)); got != 0 {
		t.Fatalf("a successful handshake left the window open: %v", got)
	}
}

func TestRestartTrackerMarksAndMeasurementsExpire(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var r restartTracker
	r.markClosed("p", t0)
	if r.consume("p", t0.Add(restartMarkTTL)) {
		t.Fatal("a mark older than its TTL still counted as a restart")
	}
	r.markClosed("p", t0)
	if !r.consume("p", t0.Add(restartMarkTTL-time.Second)) {
		t.Fatal("a mark inside its TTL did not count")
	}
	// A measurement older than its TTL says nothing about the path now: a remote peer keeps the normal timeout,
	// a peer on this machine falls back to the floor.
	r.succeeded("far", 100*time.Millisecond, t0)
	r.markClosed("far", t0.Add(handshakeTookTTL+time.Minute))
	r.consume("far", t0.Add(handshakeTookTTL+time.Minute))
	if got := r.wait("far", false, t0.Add(handshakeTookTTL+time.Minute)); got != 0 {
		t.Fatalf("a stale measurement set a short wait for a remote peer: %v", got)
	}
	if got := r.wait("here", true, t0); got != peerRestartHandshake {
		t.Fatalf("a local peer with no measurement got %v, want %v", got, peerRestartHandshake)
	}
}

// A peer on this machine with no measurement got the 300 ms floor forever: a timed-out handshake recorded nothing, so
// on a loaded machine whose local handshake needs more, every dial failed at 300 ms. A timeout now counts as "took at
// least the wait": the next dial waits three times longer, then the normal timeout; a success restores the fast path.
func TestRestartTrackerLocalPeerSlowerThanTheFloorReachesTheNormalTimeout(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var r restartTracker
	wait := r.wait("here", true, t0)
	if wait != peerRestartHandshake {
		t.Fatalf("first local wait %v, want the floor", wait)
	}
	r.failed("here", wait, t0.Add(wait))
	if wait = r.wait("here", true, t0.Add(time.Second)); wait != 3*peerRestartHandshake {
		t.Fatalf("after a timed-out floor the wait is %v, want %v", wait, 3*peerRestartHandshake)
	}
	r.failed("here", wait, t0.Add(2*time.Second))
	if wait = r.wait("here", true, t0.Add(3*time.Second)); wait != 0 {
		t.Fatalf("after two timeouts the wait is %v, want the normal timeout", wait)
	}
	r.succeeded("here", 40*time.Millisecond, t0.Add(4*time.Second))
	if wait = r.wait("here", true, t0.Add(5*time.Second)); wait != peerRestartHandshake {
		t.Fatalf("a fast handshake left the wait at %v, want the floor", wait)
	}
	// A dial on the normal timeout that fails says nothing about the path: nothing is recorded.
	r.failed("far", 0, t0)
	if _, recorded := r.took["far"]; recorded || r.wait("far", false, t0) != 0 {
		t.Fatal("a normal-timeout failure was recorded as a measurement")
	}
}

// P-15: a local peer's 300 ms wait cut a 324 ms handshake right after a daemon restart, when the carrier dial had waited
// for a relay round trip. A slow carrier dial lengthens the short wait; a fast one leaves it.
func TestShortHandshakeWaitIsNoShorterThanTheCarrierDialSays(t *testing.T) {
	for _, c := range []struct{ wait, carrier, want time.Duration }{
		{peerRestartHandshake, 5 * time.Millisecond, peerRestartHandshake},
		{peerRestartHandshake, 200 * time.Millisecond, 600 * time.Millisecond},
		{peerRestartHandshake, 501 * time.Millisecond, 0},
		{900 * time.Millisecond, 100 * time.Millisecond, 900 * time.Millisecond},
		{0, 5 * time.Millisecond, 0},
	} {
		if got := atLeastCarrier(c.wait, c.carrier); got != c.want {
			t.Errorf("atLeastCarrier(%v, %v) = %v, want %v", c.wait, c.carrier, got, c.want)
		}
	}
}

// Only a recent measurement counts: an unmeasured or stale peer is what the carrier rule (handshakeWait) applies to.
func TestRestartTrackerMeasuredOnlyWithinTheMeasurementTTL(t *testing.T) {
	var r restartTracker
	t0 := time.Unix(1_000_000, 0)
	if r.measured("here", t0) {
		t.Fatal("an unmeasured peer counts as measured")
	}
	r.succeeded("here", 20*time.Millisecond, t0)
	if !r.measured("here", t0.Add(time.Minute)) {
		t.Fatal("a fresh measurement is not counted")
	}
	if r.measured("here", t0.Add(handshakeTookTTL)) {
		t.Fatal("a stale measurement still counts")
	}
}

// P-15: on a loaded Mac the host answered a dial's first flight 1.35 s late, so every 1 s attempt lost and the CLI's
// 15 s bound ended the dial. A retry on a path with the normal wait waits retryHandshakeLimit, or less when the dial's
// deadline is closer; the first attempt and a restart wait (non-zero) keep their short wait.
func TestRetryAfterAFailedAttemptWaitsLongerForTheHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if got := retryHandshake(ctx, 0, 0); got != 0 {
		t.Fatalf("first attempt wait %s, want the normal 0", got)
	}
	if got := retryHandshake(ctx, 0, 1); got != retryHandshakeLimit {
		t.Fatalf("retry wait %s, want %s", got, retryHandshakeLimit)
	}
	near, cancelNear := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancelNear()
	if got := retryHandshake(near, 0, 2); got < 2*time.Second || got > 3*time.Second {
		t.Fatalf("retry wait %s, want the time left until the dial's deadline", got)
	}
	if got := retryHandshake(ctx, 300*time.Millisecond, 2); got != 300*time.Millisecond {
		t.Fatalf("restart wait became %s", got)
	}
	if got := retryHandshake(context.Background(), 0, 1); got != retryHandshakeLimit {
		t.Fatalf("unbounded retry wait %s, want %s", got, retryHandshakeLimit)
	}
}
