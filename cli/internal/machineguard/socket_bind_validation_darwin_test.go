//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// bindDarwinSocket takes only an unbound IPv4 TCP socket and closes every descriptor it is given, accepted or not:
// a UDP socket and an already bound TCP socket are refused for what they are, and a cancelled start binds nothing.
func TestDarwinSocketDescriptorValidation(t *testing.T) {
	for _, tt := range []struct {
		kind int
		want string
	}{{unix.SOCK_DGRAM, "another kind"}, {unix.SOCK_STREAM, "bound"}} {
		fd, err := unix.Socket(unix.AF_INET, tt.kind, 0)
		if err != nil {
			t.Fatal(err)
		}
		if tt.kind == unix.SOCK_STREAM {
			if err = unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
				unix.Close(fd)
				t.Fatal(err)
			}
		}
		listener, err := bindDarwinSocket(t.Context(), fd, unix.SOCK_STREAM, "127.100.1.4:54389", "")
		if listener != nil {
			listener.Close()
			t.Fatal("invalid socket accepted")
		}
		if err == nil || errors.Is(err, ErrPortInUse) || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("wrong failure, want %q: %v", tt.want, err)
		}
		if _, err = unix.Getsockname(fd); !errors.Is(err, unix.EBADF) {
			t.Fatal("rejected descriptor leaked", err)
		}
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_TCP)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = bindDarwinSocket(ctx, fd, unix.SOCK_STREAM, "127.100.1.4:54389", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = unix.Getsockname(fd); !errors.Is(err, unix.EBADF) {
		t.Fatal("canceled descriptor leaked", err)
	}
}
