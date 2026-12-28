package quicforward

import (
	"bytes"
	"net/netip"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	maxClients = 65536
	clientIdle = routeIdle
	// newFor is how long a client that has not proven its address is remembered without a packet.
	newFor = 10 * time.Second
	// evictFrom is how many clients are compared to make room for a new one when all places are taken.
	evictFrom = 16
	// amplification is how many times the bytes of an unproven address may be sent to it (RFC 9000 8.1).
	amplification = 3
)

type clientKey struct {
	addr  netip.AddrPort
	route *route
}

// client is one address on one route. The holder's QUIC server keeps the protocol's limits for an address that has proven nothing, a
// changed one included; these are a second bound. They cannot stop a holder that tells its connection IDs to someone else, but such a
// holder sends every byte itself and gains nothing in size.
type client struct {
	seen    time.Time
	oob     []byte // the control messages of its last packet
	from    []byte // the same as those of a reply: from the address the client sent to
	in, out int
	// proven: it sent an ID a holder made for this route. A client that has a connection of its own to the route can send that ID in
	// another's name, so what bounds the answers to such an address is the holder's QUIC server, per connection.
	proven bool
}

type clients map[clientKey]*client

func (cs clients) received(addr netip.AddrPort, r *route, p packet, known bool, now time.Time) {
	key := clientKey{addr, r}
	cl := cs[key]
	if cl == nil {
		if len(cs) >= maxClients {
			cs.evict()
		}
		cl = &client{}
		cs[key] = cl
	}
	cl.seen = now
	cl.in += len(p.data)
	cl.proven = cl.proven || known && cl.out > 0
	if cl.from == nil || !bytes.Equal(cl.oob, p.oob) {
		cl.oob, cl.from = bytes.Clone(p.oob), replyFrom(p.oob)
	}
}

// reply counts size bytes to a client and returns the control message to send them with.
func (cs clients) reply(addr netip.AddrPort, r *route, size int, now time.Time) (from []byte, ok bool) {
	cl := cs[clientKey{addr, r}]
	if cl == nil || !cl.proven && cl.out+size > amplification*cl.in {
		return nil, false
	}
	cl.out += size
	if cl.proven {
		cl.seen = now
	}
	return cl.from, true
}

// evict makes room: of a few clients it drops the one seen longest ago, and one with a proven address only when all are.
func (cs clients) evict() {
	var worst clientKey
	var found *client
	n := 0
	for key, cl := range cs {
		if found == nil || found.proven && !cl.proven || found.proven == cl.proven && cl.seen.Before(found.seen) {
			worst, found = key, cl
		}
		if n++; n == evictFrom {
			break
		}
	}
	delete(cs, worst)
}

func (cs clients) expire(now time.Time) {
	for key, cl := range cs {
		if age := now.Sub(cl.seen); age > clientIdle || !cl.proven && age > newFor {
			delete(cs, key)
		}
	}
}

// replyFrom turns the control messages of a received packet into the one that sends an answer from the address it was sent to.
func replyFrom(oob []byte) []byte {
	var four ipv4.ControlMessage
	if four.Parse(oob) == nil && four.Dst != nil {
		return (&ipv4.ControlMessage{Src: four.Dst, IfIndex: four.IfIndex}).Marshal()
	}
	var six ipv6.ControlMessage
	if six.Parse(oob) == nil && six.Dst != nil {
		return (&ipv6.ControlMessage{Src: six.Dst, IfIndex: six.IfIndex}).Marshal()
	}
	return []byte{}
}
