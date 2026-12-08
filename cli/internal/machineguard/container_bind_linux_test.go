//go:build linux

package machineguard

import (
	"net"
	"testing"
)

// A container guard without rules binds the exact ip:port with no SO_MARK (which needs CAP_NET_ADMIN).
func TestContainerDirectBindNeedsNoMark(t *testing.T) {
	directBind.Store(true)
	t.Cleanup(func() { directBind.Store(false) })
	probe, err := net.Listen("tcp4", "127.100.9.9:0")
	if err != nil {
		t.Skip("127.100/16 not routable here:", err)
	}
	address := probe.Addr().String()
	probe.Close()
	listener, err := listenProtected(t.Context(), address, "127.100.0.0/16")
	if err != nil {
		t.Fatalf("direct bind: %v", err)
	}
	if listener.Addr().String() != address {
		t.Fatalf("bound %s, want %s", listener.Addr(), address)
	}
	if err := shutdownListener(listener); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
