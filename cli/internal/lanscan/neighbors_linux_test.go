package lanscan

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIPv6NeighborsAreRead(t *testing.T) {
	order := binary.NativeEndian
	row := func(state uint16, ip string, mac ...byte) []byte {
		attribute := func(kind uint16, value []byte) []byte {
			out := order.AppendUint16(order.AppendUint16(nil, uint16(4+len(value))), kind)
			out = append(out, value...)
			return append(out, make([]byte, -len(out)&3)...)
		}
		body := make([]byte, unix.SizeofNdMsg)
		body[0] = unix.AF_INET6
		order.PutUint16(body[8:], state)
		body = append(append(body, attribute(unix.NDA_DST, netip.MustParseAddr(ip).AsSlice())...), attribute(unix.NDA_LLADDR, mac)...)
		out := order.AppendUint32(nil, uint32(unix.SizeofNlMsghdr+len(body)))
		out = order.AppendUint16(out, unix.RTM_NEWNEIGH)
		return append(append(out, make([]byte, 10)...), body...)
	}
	mac := []byte{0x3c, 0x5a, 0xb4, 1, 2, 3}
	table := row(unix.NUD_STALE, "2001:db8::7", mac...)
	table = append(table, row(unix.NUD_REACHABLE, "fe80::1", mac...)...)
	table = append(table, row(unix.NUD_FAILED, "2001:db8::8", mac...)...)
	table = append(table, row(unix.NUD_NOARP, "ff02::1", 0x33, 0x33, 0, 0, 0, 1)...)
	table = append(table, row(unix.NUD_REACHABLE, "2001:db8::9", 1, 2)...)
	rows := parseNeighborMessages(table)
	if len(rows) != 2 || rows[0].ip != netip.MustParseAddr("2001:db8::7") || rows[0].mac.String() != "3c:5a:b4:01:02:03" || rows[1].ip != netip.MustParseAddr("fe80::1") {
		t.Fatalf("rows %v", rows)
	}
	if rows := parseNeighborMessages(table[:len(table)-3]); len(rows) != 0 { // a cut answer is no answer
		t.Fatalf("a cut table gave %v", rows)
	}
	if _, err := readNeighbors(); err != nil { // the kernel's own
		t.Fatal(err)
	}
}
