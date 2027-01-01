//go:build darwin || linux

// Package hostruntimeentry starts the config sync worker with the implementation for this operating system.
package hostruntimeentry

import (
	"context"

	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

type ConfigWorkerConfig = hostruntime.ProductionConfigWorkerConfig

func RunConfigWorker(ctx context.Context, config ConfigWorkerConfig) error {
	return hostruntime.RunProductionConfigWorker(ctx, config)
}
