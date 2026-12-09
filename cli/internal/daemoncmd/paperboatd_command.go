//go:build !windows

package daemoncmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

// runPaperboatd is `pb daemon` and `pb daemon --foreground` (the same code): paperboatd, the one service. The local
// daemon runs inside the host child, `pb daemon __host`.
func runPaperboatd(ctx context.Context, command *cobra.Command, foreground bool) int {
	return hostruntimecmd.RunDaemon(ctx, hostruntimecmd.PaperboatdOptions{Foreground: foreground}, command.OutOrStdout(), command.ErrOrStderr())
}
