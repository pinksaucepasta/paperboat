//go:build darwin || linux || windows

package runtime

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// The recorder retries indefinitely: a failure is reported once per failure streak, its recovery once.
func newBandwidthObservation(ctx context.Context) func(error) {
	ctx = context.WithoutCancel(ctx)
	streak := &errorreport.Streak{Component: "paperboat-daemon", Operation: "bandwidth", Code: "control_request_failed"}
	return func(err error) {
		if err == nil {
			streak.Succeed(ctx)
		} else {
			streak.Fail(ctx, "control_request", err)
		}
	}
}
