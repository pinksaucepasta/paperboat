// Package quicprobe asks whether a QUIC server is reachable without a handshake: a packet of a version nobody speaks, which every QUIC
// server answers with a version negotiation packet (RFC 9000, sections 6 and 17.2.1).
package quicprobe

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
)

// Size is the size of a request: a server ignores a smaller first packet.
const Size = 1200

// Request is a new probe packet.
func Request() []byte {
	packet := make([]byte, Size)
	packet[0] = 0xc0
	binary.BigEndian.PutUint32(packet[1:], 0x1a2a3a4a) // reserved to force version negotiation (section 15)
	packet[5], packet[14] = 8, 8
	_, _ = rand.Read(packet[6:14])
	_, _ = rand.Read(packet[15:23])
	return packet
}

// Answers reports whether answer is the version negotiation packet for request.
func Answers(request, answer []byte) bool {
	return len(request) == Size && len(answer) >= 23 && answer[0]&0x80 != 0 && binary.BigEndian.Uint32(answer[1:]) == 0 &&
		answer[5] == 8 && bytes.Equal(answer[6:14], request[15:23]) && answer[14] == 8 && bytes.Equal(answer[15:23], request[6:14])
}
