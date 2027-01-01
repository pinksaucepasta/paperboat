package machineguard

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
)

// flow is a connection that macOS runs inside the program itself (Apple's networking in Safari and others): the kernel's list
// of connections has it without its sequence numbers, and no packet on the loopback interface reaches it.
type flow struct {
	socketTuple
	udp bool
	pid uint32
	// TCP: the byte after the last one each end sent
	sent, received uint32
}

var errFlowLayout = errors.New("unrecognized macOS kern.skywalk.stats.flow layout")

// readFlows reads a kern.skywalk.stats.flow buffer: xnu's struct sk_stats_flow (bsd/skywalk/os_stats_private.h), one per flow.
// The layout is not an API, so any other size is an error. Platform-neutral so every OS's CI runs its test.
func readFlows(buf []byte) ([]flow, error) {
	const (
		flowLen                      = 304
		pidAt, keyAt, lseqAt, rseqAt = 56, 144, 224, 264
		tcp, udp                     = 6, 17
	)
	if len(buf)%flowLen != 0 {
		return nil, errFlowLayout
	}
	le, be := binary.LittleEndian, binary.BigEndian
	var flows []flow
	for ; len(buf) > 0; buf = buf[flowLen:] {
		pid, key := le.Uint32(buf[pidAt:]), buf[keyAt:]
		version, protocol := key[2], key[3]
		if pid == 0 || protocol != tcp && protocol != udp { // 0: the kernel's own, which its list of connections has in full
			continue
		}
		var from, to netip.Addr
		switch version {
		case 4:
			from, to = netip.AddrFrom4([4]byte(key[8:])), netip.AddrFrom4([4]byte(key[24:]))
		case 0x60: // IPV6_VERSION
			from, to = netip.AddrFrom16([16]byte(key[8:])), netip.AddrFrom16([16]byte(key[24:]))
		default:
			return nil, errFlowLayout
		}
		flows = append(flows, flow{
			socketTuple: socketTuple{Source: netip.AddrPortFrom(from, be.Uint16(key[4:])), Destination: netip.AddrPortFrom(to, be.Uint16(key[6:]))},
			udp:         protocol == udp, pid: pid, sent: le.Uint32(buf[lseqAt:]), received: le.Uint32(buf[rseqAt:]),
		})
	}
	return flows, nil
}

// withFlows is open, the kernel's list, with pid's UDP flows; one that is in both is a flow.
func withFlows(open []openConnection, flows []flow, pid uint32) []openConnection {
	for _, f := range flows {
		if !f.udp || f.pid != pid {
			continue
		}
		open = slices.DeleteFunc(open, func(c openConnection) bool { return c.udp && c.socketTuple == f.socketTuple })
		open = append(open, openConnection{socketTuple: f.socketTuple, udp: true, inProgram: true})
	}
	return open
}
