package machineguard

import (
	"encoding/binary"
	"net/netip"
)

// endingPacket is what the far end of connection would send to end it, as macOS's loopback interface takes it (led by the
// address family); platform-neutral so every OS's CI runs its test.
func endingPacket(connection openConnection) []byte {
	const tcp, udp, icmp, icmp6 = 6, 17, 1, 58
	local, remote := connection.Source, connection.Destination
	if !connection.udp {
		reset := bareSegment(remote, local, connection.seq, connection.ack, tcpResetACK) // a connection still being opened takes only an answer to its SYN
		return loopbackPacket(remote.Addr(), local.Addr(), tcp, reset, 16)
	}
	sent := make([]byte, 8) // the datagram that reached nobody
	binary.BigEndian.PutUint16(sent[0:], local.Port())
	binary.BigEndian.PutUint16(sent[2:], remote.Port())
	binary.BigEndian.PutUint16(sent[4:], uint16(len(sent)))
	protocol, unreachable := byte(icmp), []byte{3, 3, 0, 0, 0, 0, 0, 0}
	if local.Addr().Is6() {
		protocol, unreachable = icmp6, []byte{1, 4, 0, 0, 0, 0, 0, 0}
	}
	unreachable = append(unreachable, loopbackPacket(local.Addr(), remote.Addr(), udp, sent, 6)[4:]...)
	return loopbackPacket(local.Addr(), local.Addr(), protocol, unreachable, 2)
}

const (
	tcpACK      = 0x10
	tcpResetACK = 0x14
)

// bareSegment is the TCP header of a packet without data, from -> to, without its checksum.
func bareSegment(from, to netip.AddrPort, seq, ack uint32, flags byte) []byte {
	segment := make([]byte, 20)
	binary.BigEndian.PutUint16(segment[0:], from.Port())
	binary.BigEndian.PutUint16(segment[2:], to.Port())
	binary.BigEndian.PutUint32(segment[4:], seq)
	binary.BigEndian.PutUint32(segment[8:], ack)
	segment[12], segment[13] = 5<<4, flags // header length
	return segment
}

// loopbackPacket is body from -> to, with its checksum put at checksumAt.
func loopbackPacket(from, to netip.Addr, protocol byte, body []byte, checksumAt int) []byte {
	const familyIPv4, familyIPv6, icmp = 2, 30, 1 // AF_INET, AF_INET6 on macOS
	source, destination := from.AsSlice(), to.AsSlice()
	var pseudo []byte // ICMP for IPv4 has none
	if protocol != icmp {
		pseudo = append(append(pseudo, source...), destination...)
		pseudo = append(pseudo, 0, 0, byte(len(body)>>8), byte(len(body)), 0, 0, 0, protocol)
	}
	binary.BigEndian.PutUint16(body[checksumAt:], internetChecksum(append(pseudo, body...)))
	if from.Is4() {
		header := make([]byte, 20)
		header[0], header[8], header[9] = 0x45, 64, protocol
		binary.BigEndian.PutUint16(header[2:], uint16(len(header)+len(body)))
		copy(header[12:], source)
		copy(header[16:], destination)
		binary.BigEndian.PutUint16(header[10:], internetChecksum(header))
		return append(append(binary.LittleEndian.AppendUint32(nil, familyIPv4), header...), body...)
	}
	header := make([]byte, 40)
	header[0], header[6], header[7] = 0x60, protocol, 64
	binary.BigEndian.PutUint16(header[4:], uint16(len(body)))
	copy(header[8:], source)
	copy(header[24:], destination)
	return append(append(binary.LittleEndian.AppendUint32(nil, familyIPv6), header...), body...)
}

// internetChecksum is RFC 1071's, over an even number of bytes or a last one padded with zero.
func internetChecksum(data []byte) uint16 {
	var sum uint32
	for i, b := range data {
		if i%2 == 0 {
			sum += uint32(b) << 8
		} else {
			sum += uint32(b)
		}
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}
