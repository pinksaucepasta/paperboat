package rootupdate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var errTestLocked = errors.New("locked")

func isTestLocked(err error) bool { return errors.Is(err, errTestLocked) }

// A lock that is released after a few attempts ends in success; removing the retry fails this on the first attempt.
func TestRetryLockedSucceedsOnceTheLockIsReleased(t *testing.T) {
	calls := 0
	err := retryLocked(context.Background(), "moving pb", isTestLocked, func() error {
		if calls++; calls < 4 {
			return errTestLocked
		}
		return nil
	})
	if err != nil || calls != 4 {
		t.Fatalf("err = %v after %d calls, want success on the 4th", err, calls)
	}
}

// Any other failure is returned at once, unchanged.
func TestRetryLockedReturnsOtherErrorsAtOnce(t *testing.T) {
	other := errors.New("no such directory")
	calls := 0
	err := retryLocked(context.Background(), "moving pb", isTestLocked, func() error { calls++; return other })
	if err != other || calls != 1 {
		t.Fatalf("err = %v after %d calls, want the error itself after 1", err, calls)
	}
}

// A lock that is never released ends after lockRetryLimit with an error naming the step and what to do.
func TestRetryLockedGivesUpAfterTheLimit(t *testing.T) {
	started := time.Now()
	err := retryLocked(context.Background(), "moving pb", isTestLocked, func() error { return errTestLocked })
	elapsed := time.Since(started)
	if !errors.Is(err, errTestLocked) || !strings.Contains(err.Error(), "moving pb") ||
		!strings.Contains(err.Error(), "close programs using pb") {
		t.Fatalf("err = %v", err)
	}
	if elapsed < lockRetryLimit || elapsed > lockRetryLimit+2*time.Second {
		t.Fatalf("gave up after %s, want about %s", elapsed, lockRetryLimit)
	}
}

// A cancelled update stops retrying at once.
func TestRetryLockedStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := retryLocked(ctx, "moving pb", isTestLocked, func() error { calls++; cancel(); return errTestLocked })
	if !errors.Is(err, context.Canceled) || !errors.Is(err, errTestLocked) || calls != 1 {
		t.Fatalf("err = %v after %d calls", err, calls)
	}
}
