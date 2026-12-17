//go:build linux || darwin || windows

package hostinstall

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// EnsureTray makes the menu bar app match the install: placed (or replaced after an update or rollback) on a computer
// that can show it, or removed when the install turned it off (pb install --no-menu-bar).
func EnsureTray(ctx context.Context, record statedir.Install) error {
	if record.NoMenuBar {
		return removeTray(ctx)
	}
	return placeTray(ctx)
}
