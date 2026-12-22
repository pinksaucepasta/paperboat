package udpflow

import (
	"net/netip"
	"sync"
	"time"
)

const (
	queuePackets  = 1024 // packets waiting on one connection, all clients together
	clientPackets = 256  // of them, one client's; with all of them a flood costs quiet clients twice the packets (measured)
	quantum       = 1500 // bytes a client may send per round
	// maxAge is how long a packet may wait. A game, a call or a VPN has already moved on by then, and passing it on
	// late only keeps the queue long.
	maxAge = 250 * time.Millisecond
)

type queued struct {
	channel *Channel
	client  netip.AddrPort
	payload []byte
	at      time.Time
}

type queueKey struct {
	channel *Channel
	address netip.Addr
}

type clientQueue struct {
	key     queueKey
	packets []queued
	deficit int
}

// queue is a fair queue over client addresses (deficit round robin, as Linux fq_codel): a client that sends too much
// loses its own packets, and one that sends little never waits behind it. When it is full the oldest packet of the
// longest client queue goes, because for UDP the newest packet is the useful one.
type queue struct {
	mu      sync.Mutex
	clients map[queueKey]*clientQueue
	active  []*clientQueue
	total   int
	wake    chan struct{}
}

func newQueue() *queue {
	return &queue{clients: map[queueKey]*clientQueue{}, wake: make(chan struct{}, 1)}
}

func (q *queue) push(p queued) {
	q.mu.Lock()
	key := queueKey{p.channel, AddressKey(p.client.Addr())}
	c := q.clients[key]
	if c == nil {
		c = &clientQueue{key: key}
		q.clients[key] = c
		q.active = append(q.active, c)
	}
	c.packets = append(c.packets, p)
	q.total++
	var dropped *Channel
	if len(c.packets) > clientPackets {
		dropped = q.dropOldest(c)
	} else if q.total > queuePackets {
		longest := c
		for _, other := range q.active {
			if len(other.packets) > len(longest.packets) {
				longest = other
			}
		}
		dropped = q.dropOldest(longest)
	}
	q.mu.Unlock()
	if dropped != nil {
		dropped.stats.DroppedQueue.Add(1)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// dropOldest never empties a queue: it is only called on one that holds more than one packet, or the full queue's longest.
func (q *queue) dropOldest(c *clientQueue) *Channel {
	channel := c.packets[0].channel
	c.packets[0] = queued{}
	c.packets = c.packets[1:]
	q.total--
	return channel
}

// pop returns the next packet to send; ok is false when the queue is empty.
func (q *queue) pop(now time.Time) (queued, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.active) > 0 {
		c := q.active[0]
		if len(c.packets) == 0 {
			q.active[0] = nil
			q.active = q.active[1:]
			delete(q.clients, c.key)
			continue
		}
		p := c.packets[0]
		if now.Sub(p.at) > maxAge || p.channel.closed() {
			q.dropOldest(c)
			p.channel.stats.DroppedStale.Add(1)
			continue
		}
		if c.deficit <= 0 {
			c.deficit += quantum
			q.active[0] = nil
			q.active = append(q.active[1:], c)
			continue
		}
		c.deficit -= len(p.payload)
		q.dropOldest(c)
		return p, true
	}
	return queued{}, false
}

// AddressKey is the unit one client is counted by: an IPv4 address, or an IPv6 /64 (one host's usual allocation).
func AddressKey(address netip.Addr) netip.Addr {
	if address.Is4() {
		return address
	}
	prefix, err := address.Prefix(64)
	if err != nil {
		return address
	}
	return prefix.Addr()
}
