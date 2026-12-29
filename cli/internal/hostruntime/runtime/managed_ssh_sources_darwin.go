//go:build darwin

package runtime

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// managedSSHSources asks the machine guard for the bridge's source addresses while sessions use them.
func managedSSHSources() *managedssh.SourceKeeper {
	return managedssh.NewSourceKeeper(func(ctx context.Context) (managedssh.SourceGuard, error) {
		client, err := machineguard.Connect(ctx, "")
		if err != nil {
			return nil, err // not a nil *Client inside the interface
		}
		return client, nil
	})
}
