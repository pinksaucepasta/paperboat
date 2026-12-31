package daemoncmd

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// environmentDeliverGap gathers the changes of one pairing into one run and spaces the runs of a busy team.
const environmentDeliverGap = 5 * time.Second

// deliverEnvironment gives new machines the ENV they may have whenever the account's machines changed. pb does it, with
// the keys this computer has open; a failure waits for the next change.
func deliverEnvironment(ctx context.Context, run recipeRunner, changed <-chan struct{}, gap time.Duration) {
	defer safego.Report()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(gap):
		}
		if _, err := run(ctx, "env", "__deliver"); err != nil && ctx.Err() == nil {
			diagnosticlog.TryWarn("new machines were not given the variables", "error", err)
		}
	}
}
