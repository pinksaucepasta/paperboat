package machineguard

import (
	"encoding/binary"
	"errors"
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

// A list that is not complete still ends what it has, and the failure is kept; a connection in both lists is there once.
func TestEndListed(t *testing.T) {
	tuple := func(from, to string) socketTuple {
		return socketTuple{Source: netip.MustParseAddrPort(from), Destination: netip.MustParseAddrPort(to)}
	}
	tcp := openConnection{socketTuple: tuple("192.168.1.2:50001", "8.8.8.8:443"), seq: 1}
	local := openConnection{socketTuple: tuple("192.168.1.2:50002", "192.168.1.3:443"), seq: 1}
	http3 := openConnection{socketTuple: tuple("192.168.1.2:50003", "8.8.8.8:443"), udp: true}
	flows := []flow{{socketTuple: http3.socketTuple, udp: true, pid: 7}, {socketTuple: http3.socketTuple, udp: true, pid: 8}, {socketTuple: tcp.socketTuple, pid: 7}}
	inProgram := http3
	inProgram.inProgram = true
	if got := withFlows([]openConnection{tcp, http3}, flows, 7); !reflect.DeepEqual(got, []openConnection{tcp, inProgram}) {
		t.Fatalf("%+v", got)
	}

	var ended []openConnection
	end := func(open []openConnection) error { ended = append(ended, open...); return nil }
	if err := endListed(withFlows([]openConnection{tcp, local}, nil, 7), errFlowLayout, nil, end); !errors.Is(err, errFlowLayout) || !reflect.DeepEqual(ended, []openConnection{tcp}) {
		t.Fatalf("ended %+v, %v", ended, err)
	}
	gone := func([]openConnection) error { t.Fatal("ends connections of a program that is gone"); return nil }
	if err := endListed(nil, errAttributionNotFound, nil, gone); !errors.Is(err, errAttributionNotFound) {
		t.Fatal(err)
	}
}
