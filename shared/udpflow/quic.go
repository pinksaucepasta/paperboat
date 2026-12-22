package udpflow

import "bytes"

// quicExchange recognizes a QUIC connection. Its client may never repeat bytes we can read: quic-go's moves at once to a
// connection ID the server sent it encrypted. But a QUIC server itself sends an address that has not proven itself no
// more than three times what it received (RFC 9000, 8.1), so once a handshake has gone back and forth and the server
// sends packets of an open connection, the flow needs no limit of ours. A service that does not speak QUIC cannot be made to look
// like it: the answer must carry the client's connection ID in its place and one of the server's own.
type quicExchange struct {
	version, client, chosen string // the client's hello: version, its own connection ID, the one it chose for the server
	answered, continued     bool
}

// inbound takes a packet of the client.
func (q *quicExchange) inbound(packet []byte) {
	if q.answered {
		q.continued = true
		return
	}
	if version, to, from, ok := quicLongHeader(packet); ok && len(packet) >= 1200 && len(to) >= 8 { // RFC 9000, 14.1 and 7.2
		q.version, q.client, q.chosen = string(version), string(from), string(to)
	}
}

// outbound takes a packet of the service and reports whether the connection is open.
func (q *quicExchange) outbound(packet []byte) bool {
	if q.version == "" || len(packet) == 0 {
		return false
	}
	if q.continued {
		return packet[0]&0xc0 == 0x40 // the short header of an open connection
	}
	if version, to, from, ok := quicLongHeader(packet); ok && len(from) > 0 &&
		string(version) == q.version && string(to) == q.client && string(from) != q.chosen && string(from) != q.client {
		q.answered = true
	}
	return false
}

// quicLongHeader splits the header every QUIC version has (RFC 8999, 5.1): the version and both connection IDs.
func quicLongHeader(packet []byte) (version, to, from []byte, ok bool) {
	if len(packet) < 7 || packet[0]&0x80 == 0 || bytes.Equal(packet[1:5], []byte{0, 0, 0, 0}) { // 0 is version negotiation
		return nil, nil, nil, false
	}
	version, rest := packet[1:5], packet[5:]
	for _, id := range []*[]byte{&to, &from} {
		if len(rest) == 0 || int(rest[0]) > 20 || len(rest) < 1+int(rest[0]) {
			return nil, nil, nil, false
		}
		*id, rest = rest[1:1+rest[0]], rest[1+rest[0]:]
	}
	return version, to, from, true
}
