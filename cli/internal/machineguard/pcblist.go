package machineguard

import (
	"encoding/binary"
	"errors"
	"net/netip"
)

// parsePCBList finds the sockets with tuple in a macOS net.inet.tcp.pcblist_n buffer.
func parsePCBList(buf []byte, tuple socketTuple) ([]socketOwner, error) {
	var owners []socketOwner
	err := readPCBList(buf, true, func(p pcb) {
		if p.tuple == tuple {
			owners = append(owners, socketOwner{Tuple: tuple, UID: p.uid, Established: p.state == tcpsEstablished, Live: livePCBState(p.state)})
		}
	})
	if err != nil {
		return nil, err
	}
	return owners, nil
}

// pcb is one socket of a macOS connection list: pid is the process that used it last. TCP: next is the byte it expects next,
// sent the one after the last it sent.
type pcb struct {
	tuple                       socketTuple
	uid, pid, state, next, sent uint32
}

const tcpsEstablished = 4 // xnu netinet/tcp_fsm.h

// readPCBList hands each every IPv4 and IPv6 socket of a net.inet.tcp.pcblist_n or (tcp false) net.inet.udp.pcblist_n
// buffer: an xinpgen header, then records each led by its own length and kind, 8-byte aligned, until a trailing xinpgen;
// one connection is an XSO_INPCB record followed by its XSO_SOCKET, buffer and, for TCP, XSO_TCPCB records. The fields
// follow xnu's xinpcb_n, xsocket_n and xtcpcb_n.
// Those layouts are not an API, so a record of any other length, a broken buffer or a socket that does not belong to
// its connection is an error: no attribution rather than a guess.
func readPCBList(buf []byte, tcp bool, each func(pcb)) error {
	const (
		xsoSocket, xsoInpcb, xsoTCPCB = 0x001, 0x010, 0x020
		genLen                        = 24 // sizeof(struct xinpgen)
		inpcbLen, socketLen, tcpcbLen = 104, 104, 204
		inpIPv4, inpIPv6              = 0x1, 0x2 // INP_IPV4, INP_IPV6 in inp_vflag
	)
	le := binary.LittleEndian
	if len(buf) < genLen || le.Uint32(buf) != genLen {
		return errPCBLayout
	}
	var inpcb, socket, tcpcb []byte
	flush := func() error {
		if inpcb == nil {
			return nil
		}
		if socket == nil || (tcpcb != nil) != tcp || le.Uint64(socket[28:]) != le.Uint64(inpcb[8:]) {
			return errPCBLayout
		}
		// inp_dependfaddr / inp_dependladdr are 16-byte unions at 48 and 64: an IPv6 address, or an IPv4 one in
		// the last 4 bytes (xnu in_pcb.h). The IPv6 case is read from the same offsets; it is unverified on a
		// live Mac (the IPv4 layout was checked on macOS 26), so the macOS suite runs the ::1 check.
		var src, dst netip.AddrPort
		known := true
		switch {
		case inpcb[44]&inpIPv4 != 0:
			src = netip.AddrPortFrom(netip.AddrFrom4([4]byte(inpcb[76:80])), binary.BigEndian.Uint16(inpcb[18:]))
			dst = netip.AddrPortFrom(netip.AddrFrom4([4]byte(inpcb[60:64])), binary.BigEndian.Uint16(inpcb[16:]))
		case inpcb[44]&inpIPv6 != 0:
			src = netip.AddrPortFrom(netip.AddrFrom16([16]byte(inpcb[64:80])), binary.BigEndian.Uint16(inpcb[18:]))
			dst = netip.AddrPortFrom(netip.AddrFrom16([16]byte(inpcb[48:64])), binary.BigEndian.Uint16(inpcb[16:]))
		default:
			known = false
		}
		if known {
			found := pcb{tuple: socketTuple{Source: src, Destination: dst}, uid: le.Uint32(socket[64:]), pid: le.Uint32(socket[68:])}
			if tcp {
				found.state, found.next, found.sent = le.Uint32(tcpcb[36:]), le.Uint32(tcpcb[80:]), le.Uint32(tcpcb[52:])
			}
			each(found)
		}
		inpcb, socket, tcpcb = nil, nil, nil
		return nil
	}
	for off := genLen; ; {
		if off+8 > len(buf) {
			return errPCBLayout
		}
		n, kind := int(le.Uint32(buf[off:])), le.Uint32(buf[off+4:])
		if n == genLen { // the trailing xinpgen
			return flush()
		}
		if n < 8 || off+n > len(buf) {
			return errPCBLayout
		}
		record := buf[off : off+n]
		switch kind {
		case xsoInpcb:
			if err := flush(); err != nil {
				return err
			}
			if n != inpcbLen {
				return errPCBLayout
			}
			inpcb = record
		case xsoSocket:
			if n != socketLen || inpcb == nil || socket != nil {
				return errPCBLayout
			}
			socket = record
		case xsoTCPCB:
			if n != tcpcbLen || inpcb == nil || tcpcb != nil {
				return errPCBLayout
			}
			tcpcb = record
		}
		off += (n + 7) &^ 7
	}
}

var errPCBLayout = errors.New("unrecognized macOS pcblist_n layout")

// livePCBState: ESTABLISHED, CLOSE_WAIT, FIN_WAIT_1, CLOSING, LAST_ACK, FIN_WAIT_2 (xnu netinet/tcp_fsm.h).
func livePCBState(state uint32) bool {
	switch state {
	case 4, 5, 6, 7, 8, 9:
		return true
	}
	return false
}

// openPCBState: a connection in use, or one still being opened (TCPS_SYN_SENT).
func openPCBState(state uint32) bool { return state == 2 || livePCBState(state) }
