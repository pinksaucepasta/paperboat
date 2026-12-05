package admission

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// serverClockAhead moves the server's clock (as this process learned it) d ahead until the test ends. Waiting out
// a short real credential instead races Admit/Accept against the expiry on a slow runner and against Windows'
// ~15.6 ms wall-clock tick on the way past it.
func serverClockAhead(t *testing.T, d time.Duration) {
	t.Helper()
	t.Cleanup(func() { serverclock.Observe(time.Now().UTC().Format(http.TimeFormat), time.Now(), time.Now()) })
	serverclock.Observe(time.Now().Add(d).UTC().Format(http.TimeFormat), time.Now(), time.Now())
}

func TestAdmittedConnectionOutlivesCredentialAndRevocationInterruptsIO(t *testing.T) {
	revoked := make(chan struct{})
	expires := time.Now().Add(time.Minute)
	lease, err := Admit(t.Context(), expires, revoked)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	stop := lease.Bind(server)
	defer stop()
	serverClockAhead(t, 10*time.Minute) // the credential expires with no real wait
	sent := make(chan error, 1)
	go func() { _, e := server.Write([]byte{42}); sent <- e }()
	client.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := io.ReadFull(client, b[:]); err != nil || b[0] != 42 {
		t.Fatalf("credential expiry closed admitted work: %v", err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if _, err := Admit(t.Context(), expires, nil); !errors.Is(err, ErrExpired) {
		t.Fatal("expired credential admitted new work", err)
	}
	blocked := make(chan error, 1)
	go func() { _, e := server.Read(b[:]); blocked <- e }()
	close(revoked)
	select {
	case err := <-blocked:
		if err == nil {
			t.Fatal("revocation did not interrupt I/O")
		}
	case <-time.After(time.Second):
		t.Fatal("revocation left blocked I/O")
	}
	if !errors.Is(lease.Check(), ErrRevoked) {
		t.Fatal("revocation cause lost", lease.Check())
	}
}

func TestWatchDoesNotMissWithdrawalDuringSubscription(t *testing.T) {
	changed := make(chan struct{})
	allowed := true
	lease, err := Admit(context.Background(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	err = lease.Watch(func() <-chan struct{} { allowed = false; close(changed); return changed }, func() bool { return allowed })
	if !errors.Is(err, ErrRevoked) {
		t.Fatal("withdrawal not observed", err)
	}
	revoked := lease.Context().Done()
	select {
	case <-revoked:
	case <-time.After(time.Second):
		t.Fatal("missed revocation during subscription")
	}
}

func TestPollBoundsLookupsAndStopJoinsWithoutRevoking(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	started, finished := make(chan struct{}), make(chan struct{})
	stop := lease.Poll(func(ctx context.Context) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > RevocationInterval {
			t.Error("authority lookup is unbounded")
		}
		close(started)
		defer close(finished)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	stop()
	select {
	case <-finished:
	default:
		t.Fatal("stop returned before lookup joined")
	}
	if err := lease.Check(); err != nil {
		t.Fatal("stopping watcher revoked admitted work", err)
	}
}

func TestPollRetainsTransientFailureAndClosesOnAuthoritativeDenial(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	first := make(chan struct{})
	calls := 0
	stop := lease.Poll(func(context.Context) error {
		calls++
		if calls == 1 {
			close(first)
			return errors.New("authority temporarily unavailable")
		}
		return ErrRevoked
	})
	defer stop()
	<-first
	if err := lease.Check(); err != nil {
		t.Fatal("transient lookup failure revoked work", err)
	}
	select {
	case <-lease.Context().Done():
	case <-time.After(2 * RevocationInterval):
		t.Fatal("authoritative denial did not revoke")
	}
	if !errors.Is(lease.Check(), ErrRevoked) {
		t.Fatal("authoritative denial lost revocation cause")
	}
}

func TestLeaseReleasesOwnedResourcesOnceBeforeCloseReturns(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var released atomic.Int32
	lease.OnDone(func() { released.Add(1) })
	lease.Revoke()
	lease.Close()
	lease.Close()
	if released.Load() != 1 {
		t.Fatal("owned resource release missing or duplicated", released.Load())
	}
	lease.OnDone(func() { released.Add(1) })
	if released.Load() != 2 {
		t.Fatal("late owned resource retained after close")
	}
}

func TestConcurrentCloseJoinsOwnedRelease(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	lease.OnDone(func() { close(entered); <-release })
	lease.Revoke()
	<-entered
	done := make(chan struct{}, 2)
	for range 2 {
		go func() { lease.Close(); done <- struct{}{} }()
	}
	select {
	case <-done:
		t.Fatal("Close returned before owned release completed")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("Close did not join owned release")
		}
	}
}

type retryAfterFailure time.Duration

func (retryAfterFailure) Error() string               { return "control plane unavailable" }
func (f retryAfterFailure) RetryAfter() time.Duration { return time.Duration(f) }

// A fleet polled a 503-ing control plane once per second per machine (2026-10-22 storm): consecutive
// transient failures must back off with jitter, up to MaxPollBackoff.
func TestPollFailureDelayBacksOffConsecutiveFailures(t *testing.T) {
	failure := errors.New("unavailable")
	if pollFailureDelay(0, nil) != 0 || pollFailureDelay(1, failure) != 0 {
		t.Fatal("a success or the first failure must keep the normal cadence")
	}
	for failures, bounds := range map[int][2]time.Duration{2: {time.Second, 2 * time.Second}, 3: {2 * time.Second, 4 * time.Second}, 6: {MaxPollBackoff / 2, MaxPollBackoff}, 40: {MaxPollBackoff / 2, MaxPollBackoff}} {
		for range 50 {
			if delay := pollFailureDelay(failures, failure); delay < bounds[0] || delay > bounds[1] {
				t.Fatalf("failures=%d delay=%v, want within %v", failures, delay, bounds)
			}
		}
	}
	if delay := pollFailureDelay(1, fmt.Errorf("wrapped: %w", retryAfterFailure(time.Hour))); delay != MaxPollRetryAfter {
		t.Fatalf("Retry-After hint delay=%v, want capped at %v", delay, MaxPollRetryAfter)
	}
}

func TestPollWaitsForRetryAfterBeforeTheNextLookup(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	var calls atomic.Int32
	stop := lease.Poll(func(context.Context) error {
		calls.Add(1)
		return retryAfterFailure(3 * RevocationInterval)
	})
	time.Sleep(2*RevocationInterval + RevocationInterval/2)
	stop()
	if got := calls.Load(); got != 1 {
		t.Fatalf("lookups during Retry-After=%d, want 1", got)
	}
	if err := lease.Check(); err != nil {
		t.Fatal("transient failure revoked work", err)
	}
}

// A refusal being confirmed after an outage must be rechecked on the next tick, not after the backoff the outage
// built up (#111: a revoked machine kept its carrier for seconds after a control-plane outage).
func TestPollRechecksPendingRevocationWithoutOutageBackoff(t *testing.T) {
	lease, err := Admit(t.Context(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	refused := make(chan time.Time, 1)
	calls := 0
	stop := lease.Poll(func(context.Context) error {
		calls++
		switch {
		case calls <= 2:
			return errors.New("control plane unavailable")
		case calls == 3:
			refused <- time.Now()
			return fmt.Errorf("refused: %w", ErrRevocationPending)
		}
		return ErrRevoked
	})
	defer stop()
	at := <-refused
	select {
	case <-lease.Context().Done():
	case <-time.After(10 * RevocationInterval):
		t.Fatal("confirmed revocation did not revoke")
	}
	// Without the reset the third consecutive failure waits 2–4 s; 1.75 ticks leaves slack under -race.
	if waited := time.Since(at); waited > RevocationInterval+RevocationInterval*3/4 {
		t.Fatalf("recheck after a pending revocation waited %v, want about one tick", waited)
	}
}
