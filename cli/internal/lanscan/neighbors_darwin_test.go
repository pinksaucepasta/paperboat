package lanscan

import (
	"syscall"
	"testing"

	"golang.org/x/net/route"
)

func TestNeighborsFromRIB(t *testing.T) {
	mac := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}
	entry := func(flags int, ip [4]byte, link []byte) route.Message {
		return &route.RouteMessage{Flags: flags, Addrs: []route.Addr{&route.Inet4Addr{IP: ip}, &route.LinkAddr{Index: 4, Addr: link}}}
	}
	messages := []route.Message{
		entry(syscall.RTF_LLINFO|syscall.RTF_HOST, [4]byte{192, 168, 1, 1}, mac),
		entry(syscall.RTF_LLINFO, [4]byte{192, 168, 1, 2}, nil),                            // incomplete
		entry(syscall.RTF_HOST, [4]byte{192, 168, 1, 3}, mac),                              // not a link-layer entry
		entry(syscall.RTF_LLINFO, [4]byte{224, 0, 0, 251}, []byte{1, 0, 0x5e, 0, 0, 0xfb}), // multicast MAC
		&route.RouteMessage{Flags: syscall.RTF_LLINFO, Addrs: []route.Addr{&route.Inet6Addr{}, &route.LinkAddr{Addr: mac}}},
	}
	rows := neighborsFromRIB(messages)
	if len(rows) != 1 || rows[0].ip.String() != "192.168.1.1" || rows[0].mac.String() != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("rows = %v", rows)
	}
}
