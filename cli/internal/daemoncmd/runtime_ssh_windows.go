//go:build windows

package daemoncmd

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

func runWindowsSSHGeneration(ctx context.Context, generation string) error {
	return windowsopenssh.RunGenerationService(ctx, generation)
}
