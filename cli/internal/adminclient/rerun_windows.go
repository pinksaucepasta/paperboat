//go:build windows

package adminclient

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// promptAvailable: a UAC prompt can appear in this session (a test seam).
var promptAvailable = elevation.ConsentPromptAvailable

// rerunElevated re-runs the same command through a UAC prompt (the installer's elevation code) and returns its exit
// code.
func rerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	return elevation.RerunElevated(ctx, executable, args)
}
