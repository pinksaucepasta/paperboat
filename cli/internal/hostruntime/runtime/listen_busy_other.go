//go:build !windows

package runtime

import (
	"errors"
	"net"
	"syscall"
)

func addressBusy(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }

// releaseListener closes this process's copy of the runtime listener; the next generation's worker already accepts
// on the same socket.
func releaseListener(listener net.Listener) error { return listener.Close() }
