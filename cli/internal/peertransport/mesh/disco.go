// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package mesh

import (
	"crypto/rand"
	"encoding/binary"

	"go4.org/mem"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-assembly
	"tailscale.com/types/key"
)

// Meow messages are sent as raw DERP packets (not disco-framed).
// They are identified by a 4-byte magic prefix, followed by a 1-byte
// message type and the message payload.

// meowMagic is the 4-byte prefix for all meow DERP packets.
// It's distinct from WireGuard message types (1-4) and
// disco's "TS💬" magic.
var meowMagic = [4]byte{'m', 'e', 'o', 'w'}

const (
	meowTypePing = 0x01 // client → server
	meowTypePong = 0x02 // server → client ("meowed")
)

// IsMeowPacket reports whether pkt starts with the meow magic prefix.
func IsMeowPacket(pkt []byte) bool {
	return len(pkt) >= 4 && [4]byte(pkt[:4]) == meowMagic
}

// meowNonceLen is the length of the handshake nonce every ping carries and its meowed echoes: the dialer takes only
// an answer to its own outstanding handshake (not a duplicate or a stale one). A ping or meowed without the nonce
// and the start id is not a handshake message.
const meowNonceLen = 8

// newStartID is the start id of an engine of process number process, then random: the number tells which of a machine's two processes
// during an update is the newer one (shared/derpquic Process), whatever the clock says. An engine made anew in the same process has
// another id and the same number.
func newStartID(process uint32) (start [meowNonceLen]byte) {
	_, _ = rand.Read(start[:]) // crypto/rand never fails
	binary.BigEndian.PutUint32(start[:], process)
	return start
}

// meowPing is the question before a dial.
type meowPing struct {
	node  key.NodePublic
	disco key.DiscoPublic
	nonce [meowNonceLen]byte
	start [meowNonceLen]byte // the asking engine's start id
	keep  [meowNonceLen]byte // the process of the asked machine the asker stays with while it lives; zero for none
	all   bool               // it goes to every process of the machine: the newest one did not answer
	left  bool               // no question: the asker has its session with the process keep and with no other
}

const (
	meowPingKeys = 4 + 1 + key.NodePublicRawLen + key.DiscoPublicRawLen
	meowPingLen  = meowPingKeys + 3*meowNonceLen + 1
	meowedLen    = 4 + 1 + 4*meowNonceLen + 1
)

func (p meowPing) encode() []byte {
	b := make([]byte, 0, meowPingLen)
	b = append(b, meowMagic[:]...)
	b = append(b, meowTypePing)
	b = p.node.AppendTo(b)
	b = p.disco.AppendTo(b)
	b = append(b, p.nonce[:]...)
	b = append(b, p.start[:]...)
	b = append(b, p.keep[:]...)
	return append(b, flag(p.all)|flag(p.left)<<1)
}

// parseMeowPing parses a question. It copies what it needs: pkt is the receiver's buffer.
func parseMeowPing(pkt []byte) (p meowPing, ok bool) {
	if len(pkt) != meowPingLen || !IsMeowPacket(pkt) || pkt[4] != meowTypePing {
		return meowPing{}, false
	}
	p.disco = key.DiscoPublicFromRaw32(mem.B(pkt[5+key.NodePublicRawLen : meowPingKeys]))
	// Sealing to a low-order key panics (x/crypto nacl/box), and the path layer refuses such a peer.
	if p.disco.IsLowOrder() {
		return meowPing{}, false
	}
	p.node = key.NodePublicFromRaw32(mem.B(pkt[5 : 5+key.NodePublicRawLen]))
	copy(p.nonce[:], pkt[meowPingKeys:])
	copy(p.start[:], pkt[meowPingKeys+meowNonceLen:])
	copy(p.keep[:], pkt[meowPingKeys+2*meowNonceLen:])
	p.all, p.left = pkt[meowPingLen-1]&1 != 0, pkt[meowPingLen-1]&2 != 0
	return p, true
}

// meowed is the answer to a meowPing.
type meowed struct {
	nonce [meowNonceLen]byte // the question's
	start [meowNonceLen]byte // the answering engine's start id: another one per start, so a dialer learns the peer restarted with the same keys
	to    [meowNonceLen]byte // the start id that asked
	keep  [meowNonceLen]byte // the question's: lives is about this process
	lives bool               // the process the asker wants to keep is another one than this, and it lives
	yours bool               // to a question to all: the asker's session is with this process, or can be with no other
	other bool               // to a question to all: another process of the machine lives beside this one
}

func (a meowed) encode() []byte {
	b := make([]byte, 0, meowedLen)
	b = append(b, meowMagic[:]...)
	b = append(b, meowTypePong)
	b = append(b, a.nonce[:]...)
	b = append(b, a.start[:]...)
	b = append(b, a.to[:]...)
	b = append(b, a.keep[:]...)
	return append(b, flag(a.lives)|flag(a.yours)<<1|flag(a.other)<<2)
}

func parseMeowed(pkt []byte) (a meowed, ok bool) {
	if len(pkt) != meowedLen || !IsMeowedPacket(pkt) {
		return meowed{}, false
	}
	copy(a.nonce[:], pkt[5:])
	copy(a.start[:], pkt[5+meowNonceLen:])
	copy(a.to[:], pkt[5+2*meowNonceLen:])
	copy(a.keep[:], pkt[5+3*meowNonceLen:])
	flags := pkt[meowedLen-1]
	a.lives, a.yours, a.other = flags&1 != 0, flags&2 != 0, flags&4 != 0
	return a, true
}

func flag(set bool) byte {
	if set {
		return 1
	}
	return 0
}

// IsMeowedPacket reports whether pkt is a meowed (acknowledgment) packet.
func IsMeowedPacket(pkt []byte) bool {
	return len(pkt) >= 5 && [4]byte(pkt[:4]) == meowMagic && pkt[4] == meowTypePong
}
