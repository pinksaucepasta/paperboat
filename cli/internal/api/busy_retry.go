package api

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"time"
)

// The server answers 503 database_busy (or service_busy) with Retry-After when its transaction was rolled
// back under contention (lock or statement timeout, connection limit): nothing was applied, so the same
// request can be sent again. Pairing and enrollment repeat it a bounded number of times, waiting at least
// what Retry-After asks (capped) so a burst of installers does not turn into a burst of failures.
const (
	busyAttempts      = 4
	busyFirstDelay    = 500 * time.Millisecond
	busyMaxRetryAfter = 5 * time.Second
	busyBudget        = 20 * time.Second
)

// ServerBusy reports a 503 the server marks as a rolled-back, retryable refusal, and how long it asked to wait.
func ServerBusy(err error) (retryAfter time.Duration, ok bool) {
	var refused *APIError
	if !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable {
		return 0, false
	}
	if refused.Code != "database_busy" && refused.Code != "service_busy" {
		return 0, false
	}
	return refused.RetryAfter, true
}

// BusyDelay is the wait before attempt+1 (attempt counts from 1): jittered exponential backoff, raised to the
// server's Retry-After capped at busyMaxRetryAfter.
func BusyDelay(attempt int, retryAfter time.Duration) time.Duration {
	delay := busyFirstDelay << min(attempt-1, 4)
	wait := delay/2 + rand.N(delay/2+1)
	return max(wait, min(retryAfter, busyMaxRetryAfter))
}

// retryBusy runs attemptOnce again while the server answers database_busy/service_busy, at most busyAttempts
// times and never starting an attempt past busyBudget or after ctx ended.
func retryBusy(ctx context.Context, attemptOnce func() error) error {
	start := time.Now()
	for attempt := 1; ; attempt++ {
		err := attemptOnce()
		retryAfter, busy := ServerBusy(err)
		if !busy || attempt == busyAttempts {
			return err
		}
		wait := BusyDelay(attempt, retryAfter)
		if time.Since(start)+wait > busyBudget || !sleepContext(ctx, wait) {
			return err
		}
	}
}
