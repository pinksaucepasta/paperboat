//go:build !windows

package lanscan

import (
	"errors"
	"syscall"
)

const refusedErrno = syscall.ECONNREFUSED

// quickRefusal: only Windows needs one.
var quickRefusal func(string, string, syscall.RawConn) error

func isRefused(err error) bool {
	return errors.Is(err, refusedErrno) || errors.Is(err, syscall.ECONNRESET)
}

// isExhausted: this computer ran out of files, buffers or source ports.
func isExhausted(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.EADDRNOTAVAIL)
}

func openFiles() int {
	var limit syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit) != nil {
		return 256
	}
	return int(min(uint64(limit.Cur), 1<<16))
}
