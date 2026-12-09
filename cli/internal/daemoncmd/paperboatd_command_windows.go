//go:build windows

package daemoncmd

import (
	"context"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows/svc"
)

// runPaperboatd is `pb.exe daemon` started by the service manager as the Paperboat service. Run any other way it
// says where paperboatd runs: there is no foreground service on Windows.
func runPaperboatd(_ context.Context, command *cobra.Command, foreground bool) int {
	if inService, err := svc.IsWindowsService(); err == nil && inService && !foreground {
		if err := hostruntimecmd.RunPaperboatdWindowsService(); err != nil {
			fmt.Fprintln(command.ErrOrStderr(), "pb: the Paperboat service stopped:", err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(command.ErrOrStderr(), "pb: pb daemon runs as the Paperboat Windows service; pb daemon --foreground is for Linux containers")
	return 2
}
