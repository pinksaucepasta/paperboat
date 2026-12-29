package lanscan

import (
	"net/netip"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/net/route"
)

func TestGatewaysFromRIB(t *testing.T) {
	entry := func(flags int, destination [4]byte, gateway route.Addr) route.Message {
		return &route.RouteMessage{Flags: flags, Addrs: []route.Addr{&route.Inet4Addr{IP: destination}, gateway}}
	}
	got := gatewaysFromRIB([]route.Message{
		entry(syscall.RTF_GATEWAY, [4]byte{}, &route.Inet4Addr{IP: [4]byte{192, 168, 1, 1}}),
		entry(syscall.RTF_GATEWAY, [4]byte{10, 0, 0, 0}, &route.Inet4Addr{IP: [4]byte{192, 168, 1, 2}}), // not the default
		entry(syscall.RTF_GATEWAY, [4]byte{}, &route.LinkAddr{Index: 4}),                                // a link
		entry(0, [4]byte{}, &route.Inet4Addr{IP: [4]byte{192, 168, 1, 3}}),
	})
	if !slices.Equal(got, []netip.Addr{netip.MustParseAddr("192.168.1.1")}) {
		t.Fatalf("gateways %v", got)
	}
	if _, err := defaultGateways(); err != nil { // the real table parses
		t.Fatal(err)
	}
}
