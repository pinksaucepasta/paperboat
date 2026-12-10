//go:build windows

package reporting

import "syscall"

// platformErrnoCause names the native errnos that only this platform has.
func platformErrnoCause(value syscall.Errno) string {
	// WSAEACCES: a firewall or security product refused the socket. It is not fs.ErrPermission (GO-50).
	if value == syscall.Errno(10013) {
		return "permission_denied"
	}
	// WSAECONNRESET: the peer reset the connection. Windows reports it under its own number, not syscall.ECONNRESET.
	if value == syscall.Errno(10054) {
		return "connection_reset"
	}
	return "system_error"
}
