package udpflow

import (
	"net/netip"
	"sync"
	"time"
)

// Limits bounds the flows of one public UDP address. Zero fields take the defaults.
type Limits struct {
	Flows           int           // of one address
	FlowsPerClient  int           // of one client address, over all addresses of the edge
	FlowsAll        int           // of the whole edge
	NewFlows        Rate          // per second, of one address
	NewPerClient    Rate          // per second, of one client address
	Packets         Rate          // per second, of one client address
	Reply           Rate          // reply bytes beyond 3x for one client address that has not answered yet
	ReplyFlow       int           // of them, for one flow
	ReplyAll        Rate          // reply bytes beyond 3x for all such clients of the edge
	Idle            time.Duration // a flow whose client answered
	IdleFirstPacket time.Duration // a flow whose client has not answered yet: a lone question, or a spoofed address
}

// Rate is a token bucket.
type Rate struct{ PerSecond, Burst float64 }

// DefaultLimits. A reply allowance of 4096 bytes lets every first answer through that a real protocol gives (DNS with
// EDNS 4096 is the largest; table_test.go has one case per protocol), and the rate per client address keeps what a
// spoofed victim can receive at 16 kB/s.
func DefaultLimits() Limits {
	return Limits{
		Flows: 8192, FlowsPerClient: 512, FlowsAll: 262144,
		NewFlows: Rate{1000, 4000}, NewPerClient: Rate{50, 300}, Packets: Rate{50000, 25000},
		Reply: Rate{16 << 10, 64 << 10}, ReplyFlow: 4096, ReplyAll: Rate{4 << 20, 16 << 20},
		Idle: 5 * time.Minute, IdleFirstPacket: 30 * time.Second,
	}
}

// amplification is QUIC's bound for an address that has not proven itself (RFC 9000, 8.1).
const amplification = 3

// Verdict says what happened to a packet; the refusals are the owner's counters.
type Verdict int

const (
	Pass Verdict = iota
	DropFlowLimit
	DropClientLimit
	DropNewFlowRate
	DropPacketRate
	DropReplyLimit
	DropNoFlow
	Verdicts // how many there are
)

func (v Verdict) String() string {
	return [...]string{"pass", "flow_limit", "client_limit", "new_flow_rate", "packet_rate", "reply_limit", "no_flow"}[v]
}

type bucket struct {
	tokens float64
	at     time.Time
}

func (b *bucket) take(r Rate, n float64, now time.Time) bool {
	if b.at.IsZero() {
		b.tokens = r.Burst
	} else if passed := now.Sub(b.at).Seconds(); passed > 0 {
		b.tokens = min(r.Burst, b.tokens+passed*r.PerSecond)
	}
	b.at = now
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

// client is one client address (AddressKey), shared by its flows on every public address of the edge.
type client struct {
	flows                      int // guarded by Shared.mu
	last                       time.Time
	mu                         sync.Mutex
	packets, newFlows, replies bucket
}

// Shared is what all tables of one edge share: the client addresses and the edge-wide bounds.
type Shared struct {
	limits  Limits
	mu      sync.Mutex
	flows   int
	clients map[netip.Addr]*client
	swept   time.Time
	replies bucket
}

func NewShared(limits Limits) *Shared {
	return &Shared{limits: limits, clients: map[netip.Addr]*client{}}
}

// join takes one flow for address. A client's record outlives its flows for a minute, so closing flows does not refill
// its buckets.
func (s *Shared) join(address netip.Addr, now time.Time) (*client, Verdict) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flows >= s.limits.FlowsAll {
		return nil, DropFlowLimit
	}
	if now.Sub(s.swept) > 30*time.Second {
		s.swept = now
		for key, c := range s.clients {
			if c.flows == 0 && now.Sub(c.last) > time.Minute {
				delete(s.clients, key)
			}
		}
	}
	key := AddressKey(address)
	c := s.clients[key]
	if c == nil {
		if len(s.clients) >= 2*s.limits.FlowsAll {
			return nil, DropFlowLimit
		}
		c = &client{}
		s.clients[key] = c
	}
	c.last = now
	if c.flows >= s.limits.FlowsPerClient {
		return nil, DropClientLimit
	}
	c.mu.Lock()
	ok := c.newFlows.take(s.limits.NewPerClient, 1, now)
	c.mu.Unlock()
	if !ok {
		return nil, DropNewFlowRate
	}
	c.flows++
	s.flows++
	return c, Pass
}

func (s *Shared) leave(c *client, now time.Time) {
	s.mu.Lock()
	c.flows--
	c.last = now
	s.flows--
	s.mu.Unlock()
}

type flow struct {
	client       *client
	address      netip.AddrPort
	in, out      uint64
	answered     bool // the client sent again after our first reply
	last         time.Time
	older, newer *flow // the table's list, by last use
	firstContact bool  // which list it is on
}

func (f *flow) idle(l Limits) time.Duration {
	if f.answered {
		return l.Idle
	}
	return l.IdleFirstPacket
}

// flowList is a use-ordered list; the head is the oldest.
type flowList struct{ oldest, newest *flow }

func (l *flowList) push(f *flow) {
	f.older, f.newer = l.newest, nil
	if l.newest != nil {
		l.newest.newer = f
	} else {
		l.oldest = f
	}
	l.newest = f
}

func (l *flowList) remove(f *flow) {
	if f.older != nil {
		f.older.newer = f.newer
	} else {
		l.oldest = f.newer
	}
	if f.newer != nil {
		f.newer.older = f.older
	} else {
		l.newest = f.older
	}
	f.older, f.newer = nil, nil
}

// Table is the flow table of one public UDP address: who may send, and who may be answered.
type Table struct {
	shared   *Shared
	limits   Limits
	mu       sync.Mutex
	flows    map[netip.AddrPort]*flow
	first    flowList // the client has not answered a reply yet
	answered flowList
	newFlows bucket
}

func NewTable(shared *Shared) *Table {
	return &Table{shared: shared, limits: shared.limits, flows: map[netip.AddrPort]*flow{}}
}

// Inbound judges a packet of size bytes from a client, and opens its flow. When the table is full the oldest flow that
// never answered makes room, so a spoofed flood cannot lock real clients out; an answered flow is never pushed out.
func (t *Table) Inbound(address netip.AddrPort, size int, now time.Time) Verdict {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.flows[address]
	if f == nil {
		t.expire(now)
		full := len(t.flows) >= t.limits.Flows
		if full && t.first.oldest == nil {
			return DropFlowLimit
		}
		// The client's own limits come first: one address over them neither pushes a flow out nor uses the rate of others.
		c, verdict := t.shared.join(address.Addr(), now)
		if verdict != Pass {
			return verdict
		}
		if !t.newFlows.take(t.limits.NewFlows, 1, now) {
			t.shared.leave(c, now)
			return DropNewFlowRate
		}
		if full {
			t.drop(t.first.oldest, now)
		}
		f = &flow{client: c, address: address, firstContact: true}
		t.flows[address] = f
		t.first.push(f)
	}
	f.client.mu.Lock()
	ok := f.client.packets.take(t.limits.Packets, 1, now)
	f.client.mu.Unlock()
	if !ok {
		return DropPacketRate
	}
	if f.out > 0 {
		f.answered = true
	}
	f.in += uint64(size)
	t.touch(f, now)
	return Pass
}

// Outbound judges a reply of size bytes. Nothing goes to an address without a live flow, and an address that has not
// answered yet gets at most three times what it sent plus a small allowance.
func (t *Table) Outbound(address netip.AddrPort, size int, now time.Time) Verdict {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.flows[address]
	if f == nil || now.Sub(f.last) > f.idle(t.limits) {
		return DropNoFlow
	}
	if !f.answered {
		if over := int64(f.out) + int64(size) - amplification*int64(f.in); over > 0 {
			extra := float64(min(over, int64(size)))
			if over > int64(t.limits.ReplyFlow) || !f.client.allowReply(t.limits.Reply, extra, now) || !t.shared.allowReply(extra, now) {
				return DropReplyLimit
			}
		}
	}
	f.out += uint64(size)
	t.touch(f, now)
	return Pass
}

func (c *client) allowReply(r Rate, bytes float64, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.replies.take(r, bytes, now)
}

func (s *Shared) allowReply(bytes float64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replies.take(s.limits.ReplyAll, bytes, now)
}

func (t *Table) list(f *flow) *flowList {
	if f.firstContact {
		return &t.first
	}
	return &t.answered
}

func (t *Table) touch(f *flow, now time.Time) {
	f.last = now
	t.list(f).remove(f)
	f.firstContact = !f.answered
	t.list(f).push(f)
}

func (t *Table) drop(f *flow, now time.Time) {
	t.list(f).remove(f)
	delete(t.flows, f.address)
	t.shared.leave(f.client, now)
}

func (t *Table) expire(now time.Time) {
	for f := t.answered.oldest; f != nil && now.Sub(f.last) > t.limits.Idle; f = t.answered.oldest {
		t.drop(f, now)
	}
	for f := t.first.oldest; f != nil && now.Sub(f.last) > f.idle(t.limits); f = t.first.oldest {
		t.drop(f, now)
	}
}

// Expire drops idle flows and returns how many are left.
func (t *Table) Expire(now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expire(now)
	return len(t.flows)
}

// Close drops every flow.
func (t *Table) Close(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, f := range t.flows {
		t.drop(f, now)
	}
}
