//go:build darwin || linux || windows

package runtime

import (
	"context"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	wire "github.com/pinksaucepasta/paperboat/shared/configsync"
)

// configPlanner uses the same file and folders as the config sync worker and `pb config sync apply`.
func configPlanner(home, stateRoot string) server.ConfigPlanner {
	return func(ctx context.Context, request wire.PlanRequest) (wire.Plan, error) {
		source, err := configsync.DefaultMachineSourcePath()
		if err != nil {
			return wire.Plan{}, err
		}
		root := filepath.Join(stateRoot, "config-sync")
		return configsync.PlanForConsole(ctx, source, home, filepath.Join(root, "repository-read"), filepath.Join(root, "repository-credentials"), request)
	}
}
