package machineguard

import (
	"encoding/binary"
	"net/netip"
	"reflect"
	"testing"
)

func TestReadFlows(t *testing.T) {
	record := func(pid uint32, version, protocol byte, from, to string, sent, received uint32) []byte {
		r := make([]byte, 304)
		binary.LittleEndian.PutUint32(r[56:], pid)
		r[146], r[147] = version, protocol
		source, destination := netip.MustParseAddrPort(from), netip.MustParseAddrPort(to)
		binary.BigEndian.PutUint16(r[148:], source.Port())
		binary.BigEndian.PutUint16(r[150:], destination.Port())
		copy(r[152:], source.Addr().AsSlice())
		copy(r[168:], destination.Addr().AsSlice())
		binary.LittleEndian.PutUint32(r[224:], sent)
		binary.LittleEndian.PutUint32(r[264:], received)
		return r
	}
	tuple := func(from, to string) socketTuple {
		return socketTuple{Source: netip.MustParseAddrPort(from), Destination: netip.MustParseAddrPort(to)}
	}
	buf := record(0, 4, 6, "192.0.2.1:22", "203.0.113.1:50000", 1, 2) // the kernel's own
	buf = append(buf, record(7, 4, 6, "192.0.2.1:50001", "203.0.113.1:443", 3, 4)...)
	buf = append(buf, record(7, 0x60, 6, "[2001:db8::1]:50002", "[2001:db8::2]:443", 5, 0)...)
	buf = append(buf, record(8, 4, 17, "192.0.2.1:50003", "203.0.113.1:443", 0, 0)...)
	got, err := readFlows(buf)
	want := []flow{
		{socketTuple: tuple("192.0.2.1:50001", "203.0.113.1:443"), pid: 7, sent: 3, received: 4},
		{socketTuple: tuple("[2001:db8::1]:50002", "[2001:db8::2]:443"), pid: 7, sent: 5},
		{socketTuple: tuple("192.0.2.1:50003", "203.0.113.1:443"), udp: true, pid: 8},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := readFlows(buf[:300]); err == nil {
		t.Fatal("a record of another size is read")
	}
}
