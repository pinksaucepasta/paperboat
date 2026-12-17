//go:build windows

package runtime

import (
	"errors"
	"net"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

func addressBusy(err error) bool {
	return errors.Is(err, windows.WSAEADDRINUSE) || errors.Is(err, windows.WSAEACCES)
}

// releaseListener closes the worker's copy of the runtime listener hostd shares between generations, giving its
// completion port association up so the next generation's worker can accept on the same socket (hostdproto
// ReleaseListener).
func releaseListener(listener net.Listener) error {
	if wrapped, ok := listener.(*protocolListener); ok {
		listener = wrapped.Listener
	}
	if tcp, ok := listener.(*net.TCPListener); ok {
		return hostdproto.ReleaseListener(tcp)
	}
	return listener.Close()
}
