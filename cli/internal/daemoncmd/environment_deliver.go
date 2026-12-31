package daemoncmd

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	environmentDeliverSettle = 5 * time.Second // gathers the changes of one pairing into one run
	environmentDeliverGap    = time.Minute     // between two runs, however busy the team is
)

// deliverEnvironment gives new machines the ENV they may have whenever the account's machines changed. pb does it, with
// the keys this computer has open; a failure waits for the next change.
func deliverEnvironment(ctx context.Context, run recipeRunner, changed <-chan struct{}) {
	defer safego.Report()
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed: // holds one change that came while the last run was going or waiting
		}
		if !wait(environmentDeliverSettle) {
			return
		}
		if _, err := run(ctx, "env", "__deliver"); err != nil && ctx.Err() == nil {
			diagnosticlog.TryWarn("new machines were not given the variables", "error", err)
		}
		if !wait(environmentDeliverGap) {
			return
		}
	}
}
