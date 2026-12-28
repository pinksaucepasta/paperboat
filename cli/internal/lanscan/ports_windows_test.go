//go:build windows

package lanscan

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// On an address that is not loopback (Go itself hurries only there) a closed port is refused at once.
func TestAClosedPortIsRefusedAtOnce(t *testing.T) {
	own, err := InterfacePrefixes()
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range own {
		addr := prefix.Addr()
		if !addr.Is4() || !addr.IsPrivate() {
			continue
		}
		listener, err := net.Listen("tcp", netip.AddrPortFrom(addr, 0).String())
		if err != nil {
			continue
		}
		closed := listener.Addr().String()
		_ = listener.Close()
		start := time.Now()
		_, err = SweepDial(t.Context(), "tcp", closed)
		if took := time.Since(start); !isRefused(err) || took > 500*time.Millisecond {
			t.Fatalf("%s: %v after %s", closed, err, took)
		}
		return
	}
	t.Skip("no private IPv4 address")
}
