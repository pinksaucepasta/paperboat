//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"io"
)

// RunForeground is the old name main.go still calls. TODO(l9-p3): remove once main.go calls paperboatdRunE.
func RunForeground(ctx context.Context, stdout, stderr io.Writer) int {
	return RunDaemon(ctx, PaperboatdOptions{Foreground: true}, stdout, stderr)
}
