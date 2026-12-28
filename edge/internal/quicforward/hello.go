package quicforward

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/quic-go/quic-go/quicvarint"
)

// A client's first packets are readable for anyone who sees them: their key comes from the connection ID in their header (RFC 9001 5.2).

const (
	version1 = 1
	version2 = 0x6b3343cf // RFC 9369

	// maxHello bounds a ClientHello that spans packets. With post-quantum keys one has about 1,800 bytes.
	maxHello = 12 << 10
	// minFirstID is the shortest connection ID a client may choose for its first packets (RFC 9000 7.2).
	minFirstID = 8
	maxID      = 20
	// maxInitials is how many first packets of one datagram are read: a client sends one, or two with a changed key share.
	maxInitials = 3
)

var errNotInitial = errors.New("not a readable first QUIC packet")

// header is the part of a long header that all QUIC versions share, and what follows it.
type header struct {
	version uint32
	id      []byte // the destination connection ID
	rest    []byte
}

func isLong(packet []byte) bool { return len(packet) > 0 && packet[0]&0x80 != 0 }

func parseLong(packet []byte) (h header, ok bool) {
	if len(packet) < 7 || !isLong(packet) {
		return h, false
	}
	h.version = binary.BigEndian.Uint32(packet[1:])
	b := packet[5:]
	if h.id, b, ok = cutID(b); !ok {
		return h, false
	}
	_, h.rest, ok = cutID(b)
	return h, ok
}

func cutID(b []byte) (id, rest []byte, ok bool) {
	if len(b) == 0 || b[0] > maxID || len(b) < 1+int(b[0]) {
		return nil, nil, false
	}
	n := 1 + int(b[0])
	return b[1:n], b[n:], true
}

func (h header) initial(first byte) bool {
	switch h.version {
	case version1:
		return first&0x30 == 0
	case version2:
		return first&0x30 == 0x10
	}
	return false
}

// cryptoFrame is a piece of the ClientHello.
type cryptoFrame struct {
	offset int
	data   []byte
}

// initialFrames decrypts the client's first packets in datagram and returns the pieces of its ClientHello.
func initialFrames(datagram []byte) ([]cryptoFrame, error) {
	var frames []cryptoFrame
	for n := 0; len(datagram) > 0 && n < maxInitials; n++ {
		h, ok := parseLong(datagram)
		if !ok || !h.initial(datagram[0]) { // what follows the first packets is encrypted for the server alone
			break
		}
		token, n, err := quicvarint.Parse(h.rest)
		if err != nil || token > uint64(len(h.rest)-n) {
			return nil, errNotInitial
		}
		rest := h.rest[n+int(token):]
		length, n, err := quicvarint.Parse(rest)
		if err != nil || length > uint64(len(rest)-n) || length < 20 {
			return nil, errNotInitial
		}
		number := len(datagram) - len(rest) + n
		end := number + int(length)
		payload, err := openInitial(h, datagram[:end], number)
		if err != nil {
			return nil, err
		}
		found, err := cryptoFrames(payload)
		if err != nil {
			return nil, err
		}
		frames, datagram = append(frames, found...), datagram[end:]
	}
	if len(frames) == 0 {
		return nil, errNotInitial
	}
	return frames, nil
}

var (
	saltV1 = []byte{0x38, 0x76, 0x2c, 0xf7, 0xf5, 0x59, 0x34, 0xb3, 0x4d, 0x17, 0x9a, 0xe6, 0xa4, 0xc8, 0x0c, 0xad, 0xcc, 0xbb, 0x7f, 0x0a}
	saltV2 = []byte{0x0d, 0xed, 0xe3, 0xde, 0xf7, 0x00, 0xa6, 0xdb, 0x81, 0x93, 0x81, 0xbe, 0x6e, 0x26, 0x9d, 0xcb, 0xf9, 0xbd, 0x2e, 0xd9}
)

// openInitial removes the protection of packet, whose packet number starts at number, and leaves packet as it is.
func openInitial(h header, packet []byte, number int) ([]byte, error) {
	salt, prefix := saltV1, "quic "
	if h.version == version2 {
		salt, prefix = saltV2, "quicv2 "
	}
	initial, err := hkdf.Extract(sha256.New, h.id, salt)
	if err != nil {
		return nil, err
	}
	client, err := expand(initial, "client in", sha256.Size)
	if err != nil {
		return nil, err
	}
	key, err1 := expand(client, prefix+"key", 16)
	iv, err2 := expand(client, prefix+"iv", 12)
	mask, err3 := expand(client, prefix+"hp", 16)
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(mask)
	if err != nil {
		return nil, err
	}
	block.Encrypt(mask, packet[number+4:number+20])
	first := packet[0] ^ mask[0]&0x0f
	size := int(first&3) + 1
	unprotected := slices.Clone(packet[:number+size])
	unprotected[0] = first
	for i := range size {
		unprotected[number+i] ^= mask[1+i]
		iv[len(iv)-size+i] ^= unprotected[number+i]
	}
	if block, err = aes.NewCipher(key); err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	payload, err := aead.Open(nil, iv, packet[number+size:], unprotected)
	if err != nil {
		return nil, errNotInitial
	}
	return payload, nil
}

// expand is HKDF-Expand-Label of TLS 1.3 without a context.
func expand(secret []byte, label string, size int) ([]byte, error) {
	label = "tls13 " + label
	info := append([]byte{byte(size >> 8), byte(size), byte(len(label))}, label...)
	return hkdf.Expand(sha256.New, secret, string(append(info, 0)), size)
}

// cryptoFrames reads the frames a client can send before it has heard from the server.
func cryptoFrames(payload []byte) ([]cryptoFrame, error) {
	var frames []cryptoFrame
	for len(payload) > 0 {
		kind := payload[0]
		payload = payload[1:]
		switch kind {
		case 0, 1: // PADDING, PING
		case 6:
			offset, n, err := quicvarint.Parse(payload)
			if err != nil {
				return nil, errNotInitial
			}
			payload = payload[n:]
			size, n, err := quicvarint.Parse(payload)
			if err != nil || size > uint64(len(payload)-n) || offset+size > maxHello {
				return nil, errNotInitial
			}
			payload = payload[n:]
			frames = append(frames, cryptoFrame{int(offset), payload[:size]})
			payload = payload[size:]
		default:
			return nil, errNotInitial
		}
	}
	return frames, nil
}

// helloRecord is the ClientHello of frames as the TLS record a TCP visitor would send; nil while a piece is missing.
func helloRecord(frames []cryptoFrame) []byte {
	slices.SortStableFunc(frames, func(a, b cryptoFrame) int { return a.offset - b.offset })
	record := []byte{22, 3, 1, 0, 0}
	for _, f := range frames {
		have := len(record) - 5
		if f.offset > have {
			break
		}
		if end := f.offset + len(f.data); end > have {
			record = append(record, f.data[have-f.offset:]...)
		}
	}
	hello := record[5:]
	if len(hello) < 4 {
		return nil
	}
	size := 4 + (int(hello[1])<<16 | int(hello[2])<<8 | int(hello[3]))
	if hello[0] != 1 || len(hello) < size {
		return nil
	}
	binary.BigEndian.PutUint16(record[3:], uint16(size))
	return record[:5+size]
}
