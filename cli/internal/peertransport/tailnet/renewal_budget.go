package tailnet

import (
	"cmp"
	"context"
	"sync"
	"time"
)

// renewalBudget bounds the configuration renewals of every engine in this process, whatever asked for them
// (cadence, regional recovery, on-demand): one per 12 s, bursts of 2. A machine runs two engines on one
// credential, each in its own process (host runtime and __runtime-carrier), so a machine stays within 10 a
// minute, and each engine still renews its relay observations (valid 15 s) in time. A renewal over budget is
// not dropped; it waits for the next token, so requests in between coalesce into it. A 429 holds the budget for the
// server's Retry-After, at least one refill; a stream admission or a server-announced change waits only the
// Retry-After itself, as Tailscale's controlclient does (auto.go updateRoutine, direct.go parseRateLimitError). Uncoupled
// triggers drove one machine credential past 150 calls a minute (Linux test machine 2026-10-27, dev-e5cebaac and
// dev-b7651a0a).
// Announced changes have tokens of their own, bursts of 8 at the same refill, so they never delay another renewal. With
// both kinds without end a machine makes 20 calls a minute; the server allows it 30 and a burst of 20
// (MachinePeerNetworkConfigPerMinute), which two processes under every trigger at once stay within.
var renewalBudget = &tokenBucket{refill: 12 * time.Second, burst: 2, announcedBurst: 8}

type tokenBucket struct {
	mu     sync.Mutex
	refill time.Duration
	burst  float64
	tokens float64
	// announcedBurst (0 is burst) and announced are the same for the renewals the server announced.
	announcedBurst float64
	announced      float64
	last           time.Time
	blockedUntil   time.Time
	// retryUntil is the server's own Retry-After, the only hold an urgent renewal honours.
	retryUntil time.Time
	// granted and deferred count renewals sent and renewals that had to wait.
	granted, deferred uint64
}

// take spends a token and returns 0, or returns how long until one is available. An urgent renewal spends a
// token if there is one but waits only for a 429's hold.
func (b *tokenBucket) take(now time.Time, urgent bool) time.Duration {
	return b.takeAt(now, false, urgent)
}

// takeAnnounced spends an announced token for a renewal the server announced (a peer_network or machine_access event), or
// a spare one that leaves another renewal its own. A revocation, or each of a series of saved policies, is then renewed at
// once: over the budget the machine's grant was older than its members' and the relay refused them for up to 12 s. An event
// storm is held to the refill: announcements used to skip the budget, and churn anywhere in an account made each of its
// endpoints renew about every 36 s (FIX-PERF-SERVER, 89 machines, 2026-11-16).
func (b *tokenBucket) takeAnnounced(now time.Time) time.Duration {
	return b.takeAt(now, true, false)
}

// takeAt spends a token; an admission proceeds without one. An admission and an announced change honour only a 429's own
// hold.
func (b *tokenBucket) takeAt(now time.Time, announced, admission bool) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.tokens, b.announced, b.last = b.burst, cmp.Or(b.announcedBurst, b.burst), now
	}
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens = min(b.burst, b.tokens+float64(elapsed)/float64(b.refill))
		b.announced = min(cmp.Or(b.announcedBurst, b.burst), b.announced+float64(elapsed)/float64(b.refill))
		b.last = now
	}
	until := b.blockedUntil
	if admission || announced {
		until = b.retryUntil
	}
	if wait := until.Sub(now); wait > 0 {
		b.deferred++
		return wait
	}
	switch {
	case announced && b.announced >= 1:
		b.announced--
	case announced && b.tokens < 2:
		b.deferred++
		return b.until(b.announced)
	case b.tokens >= 1:
		b.tokens--
	case admission:
		b.tokens = 0
	default:
		b.deferred++
		return b.until(b.tokens)
	}
	b.granted++
	return 0
}

// until is how long tokens, less than one, take to be one; never 0, which would mean that one was spent: the parts of a
// token can add up to a hair less than one.
func (b *tokenBucket) until(tokens float64) time.Duration {
	return max(time.Nanosecond, time.Duration((1-tokens)*float64(b.refill)))
}

// wait blocks until a token is spent or ctx ends; an urgent wait blocks only for a 429's hold.
func (b *tokenBucket) wait(ctx context.Context, urgent bool) error {
	for {
		wait := b.take(time.Now(), urgent)
		if wait == 0 {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// retryAfter is how long the server's Retry-After still holds renewals at now.
func (b *tokenBucket) retryAfter(now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return max(0, b.retryUntil.Sub(now))
}

// waitRetryAfter blocks until the server's Retry-After has passed (re-read: a hold may be extended meanwhile) or ctx ends.
func (b *tokenBucket) waitRetryAfter(ctx context.Context) error {
	for {
		wait := b.retryAfter(time.Now())
		if wait <= 0 {
			return nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// hold blocks renewals for d (a 429's Retry-After, at least one refill); urgent ones for d alone, or one
// refill when the server named none.
func (b *tokenBucket) hold(now time.Time, d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if until := now.Add(max(d, b.refill)); until.After(b.blockedUntil) {
		b.blockedUntil = until
	}
	if d <= 0 {
		d = b.refill
	}
	if until := now.Add(d); until.After(b.retryUntil) {
		b.retryUntil = until
	}
}
