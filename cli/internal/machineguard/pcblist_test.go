package machineguard

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
)

// pcbBuffer builds a pcblist_n buffer with one connection per tuple, owned by uid in state tcpState.
func pcbBuffer(inpcbLen int, conns ...[3]any) []byte {
	le := binary.LittleEndian
	gen := func(count uint32) []byte {
		b := make([]byte, 24)
		le.PutUint32(b, 24)
		le.PutUint32(b[4:], count)
		return b
	}
	out := gen(uint32(len(conns)))
	for i, c := range conns {
		tuple, uid, state := c[0].(socketTuple), c[1].(uint32), c[2].(uint32)
		inpcb := make([]byte, inpcbLen)
		le.PutUint32(inpcb, uint32(inpcbLen))
		le.PutUint32(inpcb[4:], 0x010)
		le.PutUint64(inpcb[8:], uint64(0x1000+i))
		binary.BigEndian.PutUint16(inpcb[16:], tuple.Destination.Port())
		binary.BigEndian.PutUint16(inpcb[18:], tuple.Source.Port())
		if tuple.Source.Addr().Is6() {
			inpcb[44] = 0x2
			dst, src := tuple.Destination.Addr().As16(), tuple.Source.Addr().As16()
			copy(inpcb[48:], dst[:])
			copy(inpcb[64:], src[:])
		} else {
			inpcb[44] = 0x1
			dst, src := tuple.Destination.Addr().As4(), tuple.Source.Addr().As4()
			copy(inpcb[60:], dst[:])
			copy(inpcb[76:], src[:])
		}
		socket := make([]byte, 104)
		le.PutUint32(socket, 104)
		le.PutUint32(socket[4:], 0x001)
		le.PutUint64(socket[28:], uint64(0x1000+i))
		le.PutUint32(socket[64:], uid)
		buffers := make([]byte, 32)
		le.PutUint32(buffers, 32)
		le.PutUint32(buffers[4:], 0x002)
		tcpcb := make([]byte, 204)
		le.PutUint32(tcpcb, 204)
		le.PutUint32(tcpcb[4:], 0x020)
		le.PutUint32(tcpcb[36:], state)
		for _, r := range [][]byte{inpcb, socket, buffers, tcpcb} {
			out = append(out, r...)
			out = append(out, make([]byte, (8-len(r)%8)%8)...)
		}
	}
	return append(out, gen(0)...)
}

func TestParsePCBListAttributesAnIPv6LoopbackConnection(t *testing.T) {
	tuple := socketTuple{Source: netip.MustParseAddrPort("[::1]:50000"), Destination: netip.MustParseAddrPort("[::1]:60000")}
	other := socketTuple{Source: netip.MustParseAddrPort("[::1]:50001"), Destination: tuple.Destination}
	v4 := socketTuple{Source: netip.MustParseAddrPort("127.0.0.1:50000"), Destination: netip.MustParseAddrPort("127.0.0.1:60000")}
	owners, err := parsePCBList(pcbBuffer(104, [3]any{other, uint32(501), uint32(4)}, [3]any{tuple, uint32(502), uint32(4)}, [3]any{v4, uint32(503), uint32(4)}), tuple)
	if err != nil || len(owners) != 1 || owners[0].UID != 502 || !owners[0].Established || owners[0].Tuple != tuple {
		t.Fatalf("owners=%+v err=%v; want the one ::1 owner 502 (not the IPv4 connection on the same ports)", owners, err)
	}
}

func TestParsePCBListAttributesOnlyAnExactKnownLayout(t *testing.T) {
	tuple := socketTuple{Source: netip.MustParseAddrPort("127.0.0.1:50000"), Destination: netip.MustParseAddrPort("127.100.0.1:443")}
	other := socketTuple{Source: netip.MustParseAddrPort("127.0.0.1:50001"), Destination: tuple.Destination}
	owners, err := parsePCBList(pcbBuffer(104, [3]any{other, uint32(501), uint32(4)}, [3]any{tuple, uint32(502), uint32(4)}), tuple)
	if err != nil || len(owners) != 1 || owners[0].UID != 502 || !owners[0].Established || owners[0].Tuple != tuple {
		t.Fatalf("owners=%+v err=%v; want one established owner 502", owners, err)
	}
	if owners, err := parsePCBList(pcbBuffer(104, [3]any{tuple, uint32(502), uint32(10)}), tuple); err != nil || len(owners) != 1 || owners[0].Established {
		t.Fatalf("TIME_WAIT: owners=%+v err=%v; want one not-established owner", owners, err)
	}
	if owners, err := parsePCBList(pcbBuffer(104, [3]any{other, uint32(501), uint32(4)}), tuple); err != nil || len(owners) != 0 {
		t.Fatalf("no match: owners=%+v err=%v", owners, err)
	}
	if _, err := parsePCBList(pcbBuffer(112, [3]any{tuple, uint32(502), uint32(4)}), tuple); !errors.Is(err, errPCBLayout) {
		t.Fatalf("an unknown inpcb length must fail closed, err=%v", err)
	}
	broken := pcbBuffer(104, [3]any{tuple, uint32(502), uint32(4)})
	binary.LittleEndian.PutUint64(broken[24+104+28:], 0xdead) // the socket's so_pcb no longer names its inpcb
	if _, err := parsePCBList(broken, tuple); !errors.Is(err, errPCBLayout) {
		t.Fatalf("a socket of another connection must fail closed, err=%v", err)
	}
	full := pcbBuffer(104, [3]any{tuple, uint32(502), uint32(4)})
	if _, err := parsePCBList(full[:len(full)-30], tuple); !errors.Is(err, errPCBLayout) {
		t.Fatalf("a truncated buffer must fail closed, err=%v", err)
	}
}

// A connection list names the process and the byte a reset must name; the UDP list has no TCP record.
func TestReadPCBListNamesTheProcess(t *testing.T) {
	tuple := socketTuple{Source: netip.MustParseAddrPort("192.0.2.5:50000"), Destination: netip.MustParseAddrPort("203.0.113.9:443")}
	list := pcbBuffer(104, [3]any{tuple, uint32(501), uint32(4)})
	binary.LittleEndian.PutUint32(list[24+104+68:], 77)          // so_last_pid
	binary.LittleEndian.PutUint32(list[24+104+104+32+80:], 1234) // rcv_nxt
	binary.LittleEndian.PutUint32(list[24+104+104+32+52:], 5678) // snd_max
	var found []pcb
	if err := readPCBList(list, true, func(p pcb) { found = append(found, p) }); err != nil || len(found) != 1 || found[0] != (pcb{tuple, 501, 77, 4, 1234, 5678}) {
		t.Fatalf("TCP: %+v %v", found, err)
	}
	if err := readPCBList(list, false, func(pcb) {}); !errors.Is(err, errPCBLayout) {
		t.Fatalf("a TCP list read as UDP: %v", err)
	}
	udp := append(append([]byte{}, list[:24+104+104+32]...), list[len(list)-24:]...)
	found = nil
	if err := readPCBList(udp, false, func(p pcb) { found = append(found, p) }); err != nil || len(found) != 1 || found[0] != (pcb{tuple, 501, 77, 0, 0, 0}) {
		t.Fatalf("UDP: %+v %v", found, err)
	}
}
