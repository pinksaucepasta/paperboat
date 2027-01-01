// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package mesh

import (
	"bytes"
	"testing"

	"go4.org/mem"
	"tailscale.com/types/key"
)

func TestMeowPingRoundTrip(t *testing.T) {
	nodeKey := key.NewNode().Public()
	discoKey := key.NewDisco().Public()

	pkt := testPing(nodeKey, discoKey)
	if !IsMeowPacket(pkt) {
		t.Fatal("the ping is not a meow packet")
	}
	if IsMeowedPacket(pkt) {
		t.Error("a ping was reported as a meowed packet")
	}
	want := meowPing{node: nodeKey, disco: discoKey, nonce: testNonce, start: testStart, keep: testKept, all: true, left: true}
	if got, ok := parseMeowPing(pkt); !ok || got != want {
		t.Fatalf("parsed %+v (%v), want %+v", got, ok, want)
	}
}

func TestMeowedRoundTrip(t *testing.T) {
	pkt := testAnswer.encode()
	if !IsMeowPacket(pkt) {
		t.Fatal("the answer is not a meow packet")
	}
	if !IsMeowedPacket(pkt) {
		t.Fatal("the answer is not a meowed packet")
	}
	// A meowed packet must never parse as a ping: the receive paths in
	// tailcat.go check IsMeowedPacket first, but parseMeowPing has to
	// reject it on its own too.
	if _, ok := parseMeowPing(pkt); ok {
		t.Error("parseMeowPing accepted a meowed packet")
	}
}

func TestIsMeowPacket(t *testing.T) {
	ping := testPing(key.NewNode().Public(), key.NewDisco().Public())
	tests := []struct {
		name string
		pkt  []byte
		want bool
	}{
		{"nil", nil, false},
		{"empty", []byte{}, false},
		{"short", []byte("meo"), false},
		{"magic_only", []byte("meow"), true},
		{"wrong_magic", []byte("woem\x01"), false},
		{"wireguard_type1", []byte{1, 0, 0, 0}, false},
		{"disco_magic", []byte("TS\xf0\x9f\x92\xac"), false},
		{"ping", ping, true},
		{"meowed", testAnswer.encode(), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsMeowPacket(tt.pkt); got != tt.want {
				t.Errorf("IsMeowPacket(%q) = %v; want %v", tt.pkt, got, tt.want)
			}
		})
	}
}

func TestIsMeowedPacket(t *testing.T) {
	tests := []struct {
		name string
		pkt  []byte
		want bool
	}{
		{"nil", nil, false},
		{"magic_only", []byte("meow"), false},
		{"meowed", testAnswer.encode(), true},
		{"ping_type", []byte("meow\x01"), false},
		{"unknown_type", []byte("meow\x03"), false},
		{"wrong_magic", []byte("woem\x02"), false},
		{"meowed_with_trailer", append(testAnswer.encode(), 0xff), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsMeowedPacket(tt.pkt); got != tt.want {
				t.Errorf("IsMeowedPacket(%q) = %v; want %v", tt.pkt, got, tt.want)
			}
		})
	}
}

// TestParseMeowPingMalformed checks that parseMeowPing rejects short and
// malformed packets rather than panicking or returning partial keys. These
// packets arrive over DERP from unauthenticated senders.
func TestParseMeowPingMalformed(t *testing.T) {
	full := testPing(key.NewNode().Public(), key.NewDisco().Public())
	zeroDisco := testPing(key.NewNode().Public(), key.DiscoPublic{})
	lowOrder := [key.DiscoPublicRawLen]byte{0: 1}
	lowOrderDisco := testPing(key.NewNode().Public(), key.DiscoPublicFromRaw32(mem.B(lowOrder[:])))
	if len(zeroDisco) != meowPingLen {
		t.Fatalf("zero-disco meow is %d bytes; want %d", len(zeroDisco), meowPingLen)
	}

	tests := []struct {
		name string
		pkt  []byte
	}{
		{"nil", nil},
		{"magic_only", []byte("meow")},
		{"type_only", []byte("meow\x01")},
		{"meowed", testAnswer.encode()},
		{"unknown_type", append([]byte("meow\x7f"), full[5:]...)},
		{"truncated_node_key", full[:5+key.NodePublicRawLen-1]},
		{"truncated_disco_key", full[:meowPingKeys-1]},
		{"no_nonce", full[:meowPingKeys]},
		{"truncated_nonce", full[:meowPingKeys+meowNonceLen-1]},
		{"no_start", full[:meowPingKeys+meowNonceLen]},
		{"zero_disco_key", zeroDisco},
		{"low_order_disco_key", lowOrderDisco},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := parseMeowPing(tt.pkt); ok || got != (meowPing{}) {
				t.Fatalf("parseMeowPing(%q) = %+v, %v; want nothing", tt.pkt, got, ok)
			}
		})
	}

	// Every strict prefix of a valid ping must be rejected.
	for n := range len(full) {
		if _, ok := parseMeowPing(full[:n]); ok {
			t.Errorf("parseMeowPing accepted a %d-byte prefix of a %d-byte ping", n, len(full))
		}
	}
}

// TestMeowMagicDistinct guards the comment in disco.go: the meow magic must
// not collide with WireGuard message types or disco's magic, since all three
// share the DERP packet path.
func TestMeowMagicDistinct(t *testing.T) {
	magic := testAnswer.encode()[:4]
	for typ := byte(1); typ <= 4; typ++ {
		// WireGuard messages start with a type byte then three zero bytes.
		if bytes.Equal(magic, []byte{typ, 0, 0, 0}) {
			t.Errorf("meow magic collides with WireGuard message type %d", typ)
		}
	}
	if bytes.HasPrefix(magic, []byte("TS")) {
		t.Error("meow magic collides with disco magic")
	}
}

var testNonce = [meowNonceLen]byte{1, 2, 3, 4, 5, 6, 7, 8}

var testStart = [meowNonceLen]byte{9, 10, 11, 12, 13, 14, 15, 16}

var testKept = [meowNonceLen]byte{17, 18, 19, 20, 21, 22, 23, 24}

var testAnswer = meowed{nonce: testNonce, start: testStart, to: testNonce, keep: testKept, lives: true, yours: true, other: true}

func testPing(node key.NodePublic, disco key.DiscoPublic) []byte {
	return meowPing{node: node, disco: disco, nonce: testNonce, start: testStart, keep: testKept, all: true, left: true}.encode()
}

// The answer comes back with the question's nonce, both processes' start ids and whether the one to keep lives. Another length is no answer.
func TestMeowedCarriesItsFields(t *testing.T) {
	answer := testAnswer.encode()
	if got, ok := parseMeowed(answer); !ok || got != testAnswer {
		t.Fatalf("parsed %+v (%v), want %+v", got, ok, testAnswer)
	}
	for _, pkt := range [][]byte{answer[:5], answer[:len(answer)-1], append(answer, 0), testPing(key.NewNode().Public(), key.NewDisco().Public())} {
		if _, ok := parseMeowed(pkt); ok {
			t.Fatalf("a %d-byte packet was taken as an answer", len(pkt))
		}
	}
}
