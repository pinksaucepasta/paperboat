package tunnelcert

import (
	"context"
	"time"
)

// StaleChallengeSweeper deletes DNS-01 TXT records older than age.
type StaleChallengeSweeper interface {
	SweepStale(ctx context.Context, age time.Duration) error
}

// staleChallengeAge is past any issuance that could still need its record (ACME and propagation timeouts are
// at most 10 minutes each, the issuance lock at most 15).
const staleChallengeAge = time.Hour

// sweepEvery is how often challenge records a failed cleanup left are retried; sweepTimeout bounds one sweep
// so a slow DNS API never holds the caller's certificate work for long.
const (
	sweepEvery   = 15 * time.Minute
	sweepTimeout = 2 * time.Minute
)

// SweepStaleChallenges deletes challenge records a failed or interrupted cleanup left behind, at most once per
// sweepEvery per issuer; callers run it from their periodic loop.
func (i *ACMEIssuer) SweepStaleChallenges(ctx context.Context) error {
	s, ok := i.dnsSweeper()
	if !ok {
		return nil
	}
	i.sweepMu.Lock()
	if time.Since(i.swept) < sweepEvery {
		i.sweepMu.Unlock()
		return nil
	}
	i.swept = time.Now()
	i.sweepMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, sweepTimeout)
	defer cancel()
	return s.SweepStale(ctx, staleChallengeAge)
}

func (i *ACMEIssuer) dnsSweeper() (StaleChallengeSweeper, bool) {
	if i == nil {
		return nil, false
	}
	s, ok := i.dns.(StaleChallengeSweeper)
	return s, ok
}
