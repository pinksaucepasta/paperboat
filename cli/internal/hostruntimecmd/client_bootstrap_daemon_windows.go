//go:build windows

package hostruntimecmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func bootstrapLocalDaemonInstaller(*config.Config) func(context.Context) error {
	// The Windows install that follows the bootstrap sets up the service.
	return func(context.Context) error { return nil }
}
