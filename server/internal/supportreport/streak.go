package supportreport

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// CaptureStreak reports a failure that repeats until it recovers (a loop's retries, a dependency every request needs)
// once per streak of key (reporting.Streaks): it captures the streak's first failure (CaptureFromContext) and reports
// whether it did; the caller logs the others as before. A canceled request is no failure and does not count.
func CaptureStreak(ctx context.Context, streaks *reporting.Streaks, key, operation, stage, code string, err error) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if err == nil || errors.Is(ctx.Err(), context.Canceled) || !streaks.Fail(key, false) {
		return false
	}
	CaptureFromContext(ctx, "paperboat-server", operation, stage, code, err)
	return true
}

// EndStreak ends key's streak with one info record of how many failures it held and for how long, and returns that
// count (0 when key was not failing). It costs one atomic load when nothing is failing.
func EndStreak(ctx context.Context, streaks *reporting.Streaks, key, operation string) uint64 {
	failures, since := streaks.Recover(key)
	if failures > 0 {
		slog.InfoContext(ctx, "failure streak ended", "component", "paperboat-server", "operation", operation, "streak_failures", failures, "streak_seconds", int64(time.Since(since)/time.Second))
	}
	return failures
}
