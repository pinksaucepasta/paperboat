//go:build darwin || linux || windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// openConnectionsForUpdate counts what an update would cut on the client side: the SSH streams and access forwards
// the daemon carries (F14-02). SSH into this machine is the host child's; paperboatd's update waits for it to go idle.
func openConnectionsForUpdate(ctx context.Context) (liveconnections.Counts, error) {
	return daemonConnectionsForUpdate(ctx)
}
