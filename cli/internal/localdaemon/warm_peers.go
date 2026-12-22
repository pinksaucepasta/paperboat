package localdaemon

import (
	"context"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// warmRetryWindow is the tunnel's longest wait between two warm-ups after a failed one: until it has passed, a warm-up
// that reports no error may only have waited.
const warmRetryWindow = 10 * time.Minute

// peerWarmer is InventoryConfig.WarmPeers over DaemonConfig.WarmPeerMetadata; nil without one.
func peerWarmer(warm func(context.Context, []api.UserMachine) error, timeout time.Duration, observe func(error)) func(context.Context, []api.UserMachine) bool {
	if warm == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	var failedAt time.Time
	return func(ctx context.Context, machines []api.UserMachine) bool {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		err := warm(ctx, machines)
		observe(err)
		if err != nil {
			failedAt = time.Now()
		}
		reachable := slices.ContainsFunc(machines, func(m api.UserMachine) bool {
			return m.Online && m.InstallationGeneration > 0 && m.State != "revoked" && m.State != "deleted"
		})
		return reachable && time.Since(failedAt) > warmRetryWindow
	}
}
