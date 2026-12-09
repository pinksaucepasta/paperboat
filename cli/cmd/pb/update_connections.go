//go:build darwin || linux || windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// openConnectionsForUpdate counts what an update would cut, as the host child reports them: the SSH streams and access
// forwards its daemon carries as a client and the SSH connections into this machine its worker bridges (F14-02).
func openConnectionsForUpdate(ctx context.Context) (liveconnections.Counts, error) {
	return daemonConnectionsForUpdate(ctx)
}
