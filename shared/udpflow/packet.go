// Package udpflow carries UDP packets of many clients over one connection between an edge and a machine: the packet
// framing with fragments, a fair bounded send queue, and the flow tables of both ends. Every packet names its client,
// so there is no session to open or to lose: when the connection is replaced, the next packet simply goes over the new
// one. It knows nothing of tunnels or edges, so public and private UDP share it.
//
// Prior art: cloudflared's QUIC datagram sessions (quic/v3) drop what does not fit one datagram and must migrate a
// session; frp (pkg/proto/udp) names the client in every packet but sends all packets over one ordered stream.
package udpflow

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"time"
)

const (
	// MaxPacket is the largest UDP payload carried: a jumbo frame, and more than any packet of the public internet.
	MaxPacket = 9000

	flagIPv6     = 1 << 0
	flagFragment = 1 << 1

	channelSize  = 8
	maxHeader    = 1 + channelSize + 16 + 2
	fragmentSize = 4 + 1 + 1
	maxFragments = 16
)

// ErrFrame reports bytes that are not a packet frame.
var ErrFrame = errors.New("invalid UDP packet frame")

// ID names one channel (one UDP route's packets) on a connection.
type ID [channelSize]byte

// frame is one decoded frame. payload aliases the received bytes.
type frame struct {
	channel      ID
	client       netip.AddrPort
	fragment     bool
	packet       uint32
	index, count byte
	payload      []byte
}

// appendHeader writes a frame's header: flags, channel, client address and port.
func appendHeader(b []byte, channel ID, client netip.AddrPort, fragment bool) []byte {
	var flags byte
	address := client.Addr()
	if address.Is6() {
		flags |= flagIPv6
	}
	if fragment {
		flags |= flagFragment
	}
	b = append(b, flags)
	b = append(b, channel[:]...)
	b = append(b, address.AsSlice()...)
	return binary.BigEndian.AppendUint16(b, client.Port())
}

func parseFrame(b []byte) (frame, error) {
	var f frame
	if len(b) < 1+channelSize {
		return f, ErrFrame
	}
	flags := b[0]
	if flags&^(flagIPv6|flagFragment) != 0 {
		return f, ErrFrame
	}
	copy(f.channel[:], b[1:])
	b = b[1+channelSize:]
	size := 4
	if flags&flagIPv6 != 0 {
		size = 16
	}
	if len(b) < size+2 {
		return f, ErrFrame
	}
	address, _ := netip.AddrFromSlice(b[:size])
	f.client = netip.AddrPortFrom(address, binary.BigEndian.Uint16(b[size:]))
	b = b[size+2:]
	if flags&flagFragment != 0 {
		if len(b) <= fragmentSize {
			return f, ErrFrame
		}
		f.fragment, f.packet, f.index, f.count = true, binary.BigEndian.Uint32(b), b[4], b[5]
		b = b[fragmentSize:]
		if f.count < 2 || f.count > maxFragments || f.index >= f.count {
			return f, ErrFrame
		}
	}
	if len(b) > MaxPacket || f.client.Port() == 0 {
		return f, ErrFrame
	}
	f.payload = b
	return f, nil
}

// Client is the form a client address has on the wire and in the tables: IPv4 plain, never mapped, no zone.
func Client(address netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(address.Addr().Unmap().WithZone(""), address.Port())
}

const (
	maxPending   = 256
	pendingAfter = time.Second
)

type pendingKey struct {
	channel ID
	client  netip.AddrPort
	packet  uint32
}

type pendingPacket struct {
	key     pendingKey
	parts   [maxFragments][]byte
	missing byte
	count   byte
	size    int
	expires time.Time
}

// reassembler joins fragments. It holds at most maxPending unfinished packets; the oldest goes first. One goroutine
// uses it, so it has no lock.
type reassembler struct {
	pending map[pendingKey]*pendingPacket
	order   []*pendingPacket // oldest first; finished ones stay until they reach the front
}

// add returns the whole packet once its last fragment is in.
func (r *reassembler) add(f frame, now time.Time) ([]byte, bool) {
	key := pendingKey{f.channel, f.client, f.packet}
	p := r.pending[key]
	if p == nil {
		for len(r.order) > 0 && (r.order[0].missing == 0 || len(r.order) >= maxPending || !now.Before(r.order[0].expires)) {
			if old := r.order[0]; r.pending[old.key] == old {
				delete(r.pending, old.key)
			}
			r.order[0] = nil
			r.order = r.order[1:]
		}
		if r.pending == nil {
			r.pending = map[pendingKey]*pendingPacket{}
		}
		p = &pendingPacket{key: key, missing: f.count, count: f.count, expires: now.Add(pendingAfter)}
		r.pending[key] = p
		r.order = append(r.order, p)
	}
	if p.count != f.count || p.parts[f.index] != nil || p.size+len(f.payload) > MaxPacket {
		return nil, false
	}
	p.parts[f.index] = append([]byte(nil), f.payload...)
	p.size += len(f.payload)
	p.missing--
	if p.missing > 0 {
		return nil, false
	}
	delete(r.pending, key)
	whole := make([]byte, 0, p.size)
	for i := range p.parts[:p.count] {
		whole = append(whole, p.parts[i]...)
		p.parts[i] = nil
	}
	return whole, true
}
