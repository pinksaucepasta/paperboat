package rootupdate

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Windows keeps refusing to move an old pb.exe for a moment after the last process running it exits. Every move
// of the pb.exe slot retries that refusal every lockRetryDelay for at most lockRetryLimit.
const (
	lockRetryDelay = 100 * time.Millisecond
	lockRetryLimit = 5 * time.Second
)

// retryLocked runs op until it succeeds, fails in a way locked does not accept (returned at once), ctx ends or
// lockRetryLimit passes. step names the operation in the error a lock that is never released leaves.
func retryLocked(ctx context.Context, step string, locked func(error) bool, op func() error) error {
	deadline := time.NewTimer(lockRetryLimit)
	defer deadline.Stop()
	for {
		err := op()
		if err == nil || !locked(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", step, errors.Join(err, ctx.Err()))
		case <-deadline.C:
			return fmt.Errorf("%s: still in use after %s: %w; close programs using pb and try again", step, lockRetryLimit, err)
		case <-time.After(lockRetryDelay):
		}
	}
}
