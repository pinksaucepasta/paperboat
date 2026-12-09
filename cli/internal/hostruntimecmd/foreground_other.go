//go:build !linux && !windows

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
)

// NoSystemd is false off Linux: macOS and Windows always have their service manager.
var NoSystemd = func() bool { return false }

// ForegroundDiagnosticsDirectory is empty off Linux.
func ForegroundDiagnosticsDirectory() string { return "" }

// RunForeground is the Linux container supervisor only.
func RunForeground(_ context.Context, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "pb daemon --foreground is only available on Linux")
	return 2
}

// foregroundRunning is false off Linux: there is no container supervisor.
func foregroundRunning() bool { return false }

// foregroundSupervisorSeen is false off Linux: there is no container supervisor.
func foregroundSupervisorSeen() bool { return false }
