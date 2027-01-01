package machineguard

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// The packet comes from the far end, to exactly one connection, at the byte that connection expects.
func TestEndingPacket(t *testing.T) {
	for _, c := range []struct {
		from, to string
		header   int
	}{{"192.0.2.5:50000", "203.0.113.9:443", 20}, {"[2001:db8::5]:50000", "[2001:db8::9]:443", 40}} {
		tuple := socketTuple{Source: netip.MustParseAddrPort(c.from), Destination: netip.MustParseAddrPort(c.to)}
		reset := endingPacket(openConnection{socketTuple: tuple, seq: 1234, ack: 5678})[4:]
		tcp := reset[c.header:]
		source, _ := netip.AddrFromSlice(reset[c.header-2*tuple.Source.Addr().BitLen()/8 : c.header-tuple.Source.Addr().BitLen()/8])
		if source != tuple.Destination.Addr() || binary.BigEndian.Uint16(tcp) != 443 || binary.BigEndian.Uint16(tcp[2:]) != 50000 || binary.BigEndian.Uint32(tcp[4:]) != 1234 || binary.BigEndian.Uint32(tcp[8:]) != 5678 || tcp[13] != 0x14 {
			t.Fatalf("reset %x", reset)
		}
		unreachable := endingPacket(openConnection{socketTuple: tuple, udp: true})[4:]
		quoted := unreachable[c.header+8+c.header:]
		if binary.BigEndian.Uint16(quoted) != 50000 || binary.BigEndian.Uint16(quoted[2:]) != 443 {
			t.Fatalf("unreachable %x", unreachable)
		}
		if c.header == 20 && (internetChecksum(reset[:20]) != 0 || internetChecksum(unreachable[20:]) != 0) {
			t.Fatal("a checksum does not hold")
		}
	}
}
