//go:build darwin || linux || windows

package main

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// F14-02 (X-36): an inbound `pb ssh` into this machine is counted by the host child (its worker bridges it, see
// localapi's open connections); a manual update is refused while one is open.
func TestUpdateIsRefusedWhileSessionsAreOpen(t *testing.T) {
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.openConnections = func(context.Context) (liveconnections.Counts, error) {
			return liveconnections.Counts{SSH: 2}, nil
		}
	})
	if updateOpenConnectionsFromFile(ctx) == nil {
		t.Fatal("a manual update was not refused while sessions are open")
	}
}
