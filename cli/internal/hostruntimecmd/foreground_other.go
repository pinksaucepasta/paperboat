//go:build !linux

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// NoSystemd is false off Linux: macOS and Windows always have their service manager.
var NoSystemd = func() bool { return false }

// ForegroundHint is unused off Linux; it exists so callers need no build tags.
func ForegroundHint(string) string { return "" }

// ForegroundDiagnosticsDirectory is empty off Linux.
func ForegroundDiagnosticsDirectory() string { return "" }

// ForegroundRuntimeRoot is empty off Linux.
func ForegroundRuntimeRoot() string { return "" }

// RunForeground is the Linux container supervisor only.
func RunForeground(_ context.Context, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "pb daemon --foreground is only available on Linux")
	return 2
}

// NoInitNote is unused off Linux.
const NoInitNote = ""

// ForegroundRunning is false off Linux.
func ForegroundRunning() bool { return false }

// StartForegroundDaemon is the Linux container start only.
func StartForegroundDaemon(context.Context, string, string, io.Writer) error {
	return errors.New("starting pb daemon --foreground is only available on Linux")
}
