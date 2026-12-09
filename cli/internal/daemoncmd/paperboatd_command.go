//go:build !windows

package daemoncmd

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
)

// paperboatdRunE is the body of `pb daemon` (and `pb daemon --foreground`, the same code): paperboatd, the one
// service (CONTRACT P2). The local daemon body moves into the host child, `pb daemon __host` (P3).
// TODO(l9-p2): wire in main.go (P3 owns it): root.RunE = paperboatdRunE; `--foreground -- <command…>` passes
// hostruntimecmd.RunPaperboatd with the same options to foregroundWithChild; drop recipeEnvForForeground (P8's
// recipeenv.Run runs in paperboatd) and privilegedHostServiceCommand on Unix. Windows: `pb daemon` under the
// service manager calls P6's hostruntimecmd.RunPaperboatdWindowsService.
func paperboatdRunE(command *cobra.Command, args []string) error {
	foreground, _ := command.Flags().GetBool("foreground")
	options := hostruntimecmd.PaperboatdOptions{Foreground: foreground}
	if code := hostruntimecmd.RunDaemon(command.Context(), options, command.OutOrStdout(), command.ErrOrStderr()); code != 0 {
		return exitCodeError{code: code}
	}
	return nil
}

var _ = paperboatdRunE
