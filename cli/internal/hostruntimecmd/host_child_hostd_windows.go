//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
)

// errWindowsHostChildHostd: P3's Windows hostd inside the host child (worker_windows.go) needs the worker feature
// and activation files that P6 limited to Linux and macOS, and runtime_windows.go that P6 deleted.
var errWindowsHostChildHostd = errors.New("hostd inside the Windows host child is not available yet")

// RunHostChildHostd on Windows. TODO(l9-p3, l9-p6): restore P3's implementation once the worker files build on
// Windows again (integration of l9/p3 014bfd69ec with l9/p6 acf728b92b).
func RunHostChildHostd(context.Context, io.Writer, HostChildHostd) error {
	return errWindowsHostChildHostd
}
