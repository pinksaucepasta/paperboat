//go:build windows

package reporting

import (
	"net"
	"os"
	"syscall"
	"testing"
)

// GO-50: a socket a firewall forbids is a permission failure, a peer reset (WSAECONNRESET) is connection_reset, and so for the other network failures; other Winsock errors keep their own class.
func TestWinsockAccessDeniedIsPermissionDenied(t *testing.T) {
	for errno, want := range map[syscall.Errno]string{10013: "permission_denied", 10054: "connection_reset",
		10061: "connection_refused", 10065: "network_unreachable", 10060: "network_timeout", 10048: "address_in_use", 10055: "system_error"} {
		err := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connectex", errno)}
		if got := Project(err, Options{}); got.Cause != want || got.Errno != int(errno) {
			t.Fatalf("errno %d: cause = %q errno = %d, want %q", errno, got.Cause, got.Errno, want)
		}
	}
}
