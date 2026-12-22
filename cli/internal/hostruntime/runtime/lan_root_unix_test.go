//go:build darwin || linux

package runtime

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Only hosts of this machine's own networks are asked of paperboatd: the machine itself (every loopback service) is dialed
// here, and what the system said about a host is the error the caller branches on.
func TestLANDialsAskRootForNeighboursOnly(t *testing.T) {
	previousOpen, previousThrough := openLAN, lanThroughRoot
	t.Cleanup(func() { openLAN, lanThroughRoot = previousOpen, previousThrough })
	lanThroughRoot = true
	var asked []adminapi.LANOpenArgs
	openLAN = func(_ context.Context, args adminapi.LANOpenArgs) (*os.File, error) {
		asked = append(asked, args)
		return nil, os.NewSyscallError("connect", syscall.ECONNREFUSED)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := dialLAN(context.Background(), "tcp", listener.Addr().String())
	if err != nil || len(asked) != 0 {
		t.Fatalf("loopback: %v, asked %v", err, asked)
	}
	_ = conn.Close()
	target := netip.MustParseAddrPort("192.168.1.20:22")
	if _, err := dialThroughRoot(context.Background(), "tcp", target); !errors.Is(err, syscall.ECONNREFUSED) || len(asked) != 1 || asked[0].TCP != target {
		t.Fatalf("neighbour: %v, asked %v", err, asked)
	}
	if err := wakeLAN(net.HardwareAddr{2, 0, 0, 0, 0, 1}, target.Addr()); !errors.Is(err, syscall.ECONNREFUSED) || len(asked) != 2 || asked[1].Wake != target.Addr() {
		t.Fatalf("wake: %v, asked %v", err, asked)
	}
}
