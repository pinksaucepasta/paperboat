package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
)

// Windows has no container supervisor: Paperboat always runs as the Paperboat service.

// NoSystemd is false: Windows always has its service manager.
var NoSystemd = func() bool { return false }

// ForegroundDiagnosticsDirectory is empty on Windows.
func ForegroundDiagnosticsDirectory() string { return "" }

// RunForeground is the Linux container supervisor only.
func RunForeground(_ context.Context, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "pb daemon --foreground is only available on Linux")
	return 2
}
