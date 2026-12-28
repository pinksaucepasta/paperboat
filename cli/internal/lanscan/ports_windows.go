//go:build windows

package lanscan

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows answers with its own codes, not with the values syscall has under the Unix names.
const refusedErrno = windows.WSAECONNREFUSED

// quickRefusal makes a refused connect fail at once. By itself Windows sends the SYN again for about two seconds first;
// Go's net asks for the same, for loopback only.
func quickRefusal(_, _ string, raw syscall.RawConn) error {
	// TCP_INITIAL_RTO_PARAMETERS: the default round trip, no SYN retransmissions (mstcpip.h).
	params := struct {
		RTT     uint16
		Retries uint8
	}{0xFFFF, 0xFE}
	const sioTCPInitialRTO = 0x98000011
	return raw.Control(func(fd uintptr) {
		var returned uint32
		// Only a speed-up: where it is refused, the port takes longer.
		_ = windows.WSAIoctl(windows.Handle(fd), sioTCPInitialRTO, (*byte)(unsafe.Pointer(&params)), uint32(unsafe.Sizeof(params)), nil, 0, &returned, nil, 0)
	})
}

func isRefused(err error) bool {
	return errors.Is(err, refusedErrno) || errors.Is(err, windows.WSAECONNRESET)
}

// isExhausted: this computer ran out of handles, buffers or source ports.
func isExhausted(err error) bool {
	return errors.Is(err, windows.WSAEMFILE) || errors.Is(err, windows.WSAENOBUFS) || errors.Is(err, windows.WSAEADDRNOTAVAIL)
}

// openFiles: Windows has no per-process limit that a few hundred sockets come near.
func openFiles() int { return 1 << 16 }
