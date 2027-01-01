//go:build windows

package reporting

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// platformErrnoCause names the native errnos that only this platform has. Windows reports network failures under its own
// numbers, not as syscall.ECONNREFUSED and the like.
func platformErrnoCause(value syscall.Errno) string {
	switch value {
	case windows.WSAEACCES: // a firewall or security product refused the socket. It is not fs.ErrPermission (GO-50)
		return "permission_denied"
	case windows.WSAECONNREFUSED:
		return "connection_refused"
	case windows.WSAECONNRESET:
		return "connection_reset"
	case windows.WSAEHOSTUNREACH, windows.WSAENETUNREACH:
		return "network_unreachable"
	case windows.WSAETIMEDOUT:
		return "network_timeout"
	case windows.WSAEADDRINUSE:
		return "address_in_use"
	}
	return "system_error"
}
