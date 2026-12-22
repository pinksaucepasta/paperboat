package udpflow

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"
	"slices"
	"sync"
)

// A forged sender never sees our replies, so a client is real once it sends back bytes of a reply that nobody could have
// known: QUIC's connection ID, WireGuard's receiver index, the challenge of Steam games, a DTLS cookie, a STUN or ICE
// transaction. Every such protocol puts them near the start (or, like RakNet, at the end) of a packet. Sending again is
// no proof: a flood repeats its packet too. QUIC needs its own look (quic.go), as its clients may repeat nothing.
const (
	tokenSize    = 4
	tokenHead    = 64 // bytes looked at from the start of a packet
	tokenTail    = 16 // and at its end
	proofReplies = 4  // replies of a flow whose bytes may prove it
	proofSent    = 4 << 10
)

// proof is what one flow has shown so far; it is dropped once the flow is proven.
type proof struct {
	sent    []byte   // all the client sent, to tell its own bytes echoed to it from the service's
	full    bool     // it sent more than proofSent: later replies add nothing
	tokens  []uint32 // sorted: bytes of the replies the client could not know
	replies int
	held    int // bytes charged to the edge
	quic    quicExchange
}

// windows calls yield with each run of tokenSize bytes near the start and the end of packet.
func windows(packet []byte, yield func(uint32) bool) bool {
	head := packet[:min(len(packet), tokenHead)]
	for i := 0; i+tokenSize <= len(head); i++ {
		if !yield(binary.BigEndian.Uint32(head[i:])) {
			return false
		}
	}
	for i := max(len(head)-tokenSize+1, len(packet)-tokenTail); i+tokenSize <= len(packet); i++ {
		if !yield(binary.BigEndian.Uint32(packet[i:])) {
			return false
		}
	}
	return true
}

// echoes reports whether the client's packet carries a token.
func (p *proof) echoes(packet []byte) bool {
	return len(p.tokens) > 0 && !windows(packet, func(w uint32) bool { _, found := slices.BinarySearch(p.tokens, w); return !found })
}

// remember keeps what the client sent; without room for it, later replies cannot prove anything.
func (p *proof) remember(packet []byte, hold func(int) bool) {
	if p.full || p.replies == proofReplies {
		return
	}
	if len(p.sent)+len(packet) > proofSent || !hold(len(packet)) {
		p.full = true
		return
	}
	p.held += len(packet)
	p.sent = append(p.sent, packet...)
}

// reply takes the tokens of a reply that went to the client.
func (p *proof) reply(packet []byte, table uint64, seen *seenTokens) {
	if p.full || p.replies == proofReplies {
		return
	}
	p.replies++
	var fresh []uint32
	windows(packet, func(w uint32) bool {
		var raw [tokenSize]byte
		binary.BigEndian.PutUint32(raw[:], w)
		// Equal neighbours are padding, a counter or text more often than a secret.
		if raw[0] != raw[1] && raw[1] != raw[2] && raw[2] != raw[3] && !bytes.Contains(p.sent, raw[:]) && !slices.Contains(p.tokens, w) {
			fresh = append(fresh, w)
		}
		return true
	})
	p.tokens = append(p.tokens, seen.unseen(table, fresh)...)
	slices.Sort(p.tokens)
}

// seenTokens remembers what a service already told other clients: such bytes prove nothing. Two generations of a Bloom
// filter bound it; a false hit only leaves a client unproven.
type seenTokens struct {
	mu       sync.Mutex
	seed     maphash.Seed
	now, old []uint64
	added    int
}

const seenBits = 1 << 23

// unseen returns the tokens the service of table told nobody yet, and remembers them.
func (s *seenTokens) unseen(table uint64, tokens []uint32) []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(tokens, func(token uint32) bool { return !s.first(table, token) })
}

func (s *seenTokens) first(table uint64, token uint32) bool {
	if s.now == nil {
		s.seed, s.now, s.old = maphash.MakeSeed(), make([]uint64, seenBits/64), make([]uint64, seenBits/64)
	}
	h := maphash.Comparable(s.seed, struct {
		table uint64
		token uint32
	}{table, token})
	a, b := h%seenBits, (h>>32)%seenBits
	has := func(bits []uint64) bool { return bits[a/64]&(1<<(a%64)) != 0 && bits[b/64]&(1<<(b%64)) != 0 }
	if has(s.now) || has(s.old) {
		return false
	}
	if s.added++; s.added > seenBits/16 {
		s.now, s.old, s.added = s.old, s.now, 0
		clear(s.now)
	}
	s.now[a/64] |= 1 << (a % 64)
	s.now[b/64] |= 1 << (b % 64)
	return true
}
