//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
)

// HostChildHostd is hostd inside pb daemon __host (see worker_unix.go).
type HostChildHostd struct {
	Socket, StateDir, Executable string
	Token                        []byte
}

// errWindowsHostChildHostd: on Windows hostd still runs from the per-generation install configuration
// (runOwnerHostd); moving it into the host child needs the Windows install record from P6.
var errWindowsHostChildHostd = errors.New("hostd inside the Windows host child is not available yet")

// RunHostChildHostd on Windows. TODO(l9-p6): build runOwnerHostd's configuration from statedir and the install
// record instead of hostinstall.WindowsRuntimeConfig, with the in-memory token on an inherited handle.
func RunHostChildHostd(context.Context, io.Writer, HostChildHostd) error {
	return errWindowsHostChildHostd
}
