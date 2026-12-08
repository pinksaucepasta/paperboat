//go:build windows

package reporting

import (
	"net"
	"os"
	"syscall"
	"testing"
)

// GO-50: a socket a firewall forbids is a permission failure; other Winsock errors keep their own class.
func TestWinsockAccessDeniedIsPermissionDenied(t *testing.T) {
	for errno, want := range map[syscall.Errno]string{10013: "permission_denied", 10055: "system_error"} {
		err := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connectex", errno)}
		if got := Project(err, Options{}); got.Cause != want || got.Errno != int(errno) {
			t.Fatalf("errno %d: cause = %q errno = %d, want %q", errno, got.Cause, got.Errno, want)
		}
	}
}
