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
	Reply           Rate          // reply bytes beyond 3x for one client address in flows that sent once
	ReplyAgain      Rate          // the same, in flows that sent again after a reply but have not proven themselves
	ReplyPacket     int           // the most such bytes (WireSize, as all reply limits) one packet of the client can earn
	ReplyAll        Rate          // Reply and ReplyAgain bytes of the whole edge
	ProofBytes      int           // memory of the whole edge for telling real clients from forged ones
	Idle            time.Duration // a flow whose client sent again after a reply; NewTable may take another
	IdleFirstPacket time.Duration // a flow whose client has not: a lone question, or a forged address
}

// Rate is a token bucket.
type Rate struct{ PerSecond, Burst float64 }

// DefaultLimits are a public edge's. 4096 bytes beyond 3x for each packet of the client let every first answer through
// that a real protocol gives (DNS with EDNS 4096 is the largest; table_test.go has one case per protocol). An address in
// our replies that never proves it is real gets at most 16 kB/s when it sends once per flow, 256 kB/s when it repeats,
// and all such addresses together 16 MB/s.
func DefaultLimits() Limits {
	return Limits{
		Flows: 8192, FlowsPerClient: 512, FlowsAll: 262144,
		NewFlows: Rate{1000, 4000}, NewPerClient: Rate{50, 300}, Packets: Rate{50000, 25000},
		Reply: Rate{16 << 10, 64 << 10}, ReplyAgain: Rate{256 << 10, 256 << 10}, ReplyPacket: 4096, ReplyAll: Rate{16 << 20, 16 << 20},
		ProofBytes: 256 << 20, Idle: 5 * time.Minute, IdleFirstPacket: 30 * time.Second,
	}
}

// WireSize is what a packet costs every limit: its payload and its IPv4 and UDP headers, so that an empty one is not free.
func WireSize(payload int) int { return payload + 28 }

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
	flows             int // guarded by Shared.mu
	last              time.Time
	mu                sync.Mutex
	packets, newFlows bucket
	replies, again    bucket
}

// Shared is what all tables of one edge share: the client addresses and the edge-wide bounds.
type Shared struct {
	limits  Limits
	mu      sync.Mutex
	flows   int
	clients map[netip.Addr]*client
	swept   time.Time
	replies bucket
	proofs  int // bytes held in proofs
	seen    seenTokens
	tables  uint64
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

// trust is what a flow has shown, and which list it is on.
type trust int

const (
	once   trust = iota // the client has not sent since our first reply
	again               // it has, as a forged flood that repeats its packet does
	proven              // it sent back what only a receiver of our replies knows
	trusts
)

type flow struct {
	client       *client
	address      netip.AddrPort
	trust        trust
	replied      bool
	free         int64 // reply bytes left of 3x what the client sent
	extra        int64 // reply bytes left beyond that
	proof        *proof
	last         time.Time
	older, newer *flow // the table's list, by last use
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
	id       uint64
	mu       sync.Mutex
	flows    map[netip.AddrPort]*flow
	lists    [trusts]flowList
	newFlows bucket
	known    map[netip.AddrPort]time.Time // clients another table of this address proved, and until when
}

// NewTable is a table on shared; idle, when set, is how long a client that sent again may be silent.
func NewTable(shared *Shared, idle time.Duration) *Table {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	shared.tables++
	t := &Table{shared: shared, limits: shared.limits, id: shared.tables, flows: map[netip.AddrPort]*flow{}}
	if idle > 0 {
		t.SetIdle(idle)
	}
	return t
}

// Inbound judges a packet from a client, and opens its flow. When the table is full the oldest flow that has not proven
// itself makes room, so a forged flood cannot lock real clients out; a proven one is never pushed out.
func (t *Table) Inbound(address netip.AddrPort, payload []byte, now time.Time) Verdict {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.flows[address]
	if f == nil {
		t.expire(now)
		var victim *flow
		if len(t.flows) >= t.limits.Flows {
			if victim = t.lists[once].oldest; victim == nil {
				victim = t.lists[again].oldest
			}
			if victim == nil {
				return DropFlowLimit
			}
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
		if victim != nil {
			t.drop(victim, now)
		}
		f = &flow{client: c, address: address}
		if until, known := t.known[address]; known && now.Before(until) {
			f.trust = proven
		}
		t.flows[address] = f
		t.lists[f.trust].push(f)
	}
	f.client.mu.Lock()
	ok := f.client.packets.take(t.limits.Packets, 1, now)
	f.client.mu.Unlock()
	if !ok {
		return DropPacketRate
	}
	to := f.trust
	if f.trust != proven {
		if f.replied {
			to = again
		}
		f.free = min(f.free+amplification*int64(WireSize(len(payload))), 16*int64(MaxPacket))
		f.extra = min(f.extra+int64(t.limits.ReplyPacket), 16*int64(t.limits.ReplyPacket))
		if f.proof == nil && t.shared.holdProof(proofBase) {
			f.proof = &proof{held: proofBase}
		}
		if f.proof != nil {
			if f.proof.echoes(payload) {
				to = proven
			}
			f.proof.remember(payload, t.shared.holdProof)
			f.proof.quic.inbound(payload)
		}
	}
	f.last = now
	t.lists[f.trust].remove(f)
	f.trust = to
	t.lists[to].push(f)
	if to == proven {
		t.dropProof(f)
	}
	return Pass
}

// Outbound judges a reply. Nothing goes to an address without a live flow (only the client's own packets keep it alive),
// and one that has not proven it receives our replies gets at most three times what it sent plus a small, rate-limited allowance.
func (t *Table) Outbound(address netip.AddrPort, payload []byte, now time.Time) Verdict {
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.flows[address]
	if f == nil || now.Sub(f.last) > t.idle(f.trust) {
		return DropNoFlow
	}
	if f.trust != proven {
		size := int64(WireSize(len(payload)))
		beyond := max(size-f.free, 0)
		if beyond > f.extra || beyond > 0 && !t.shared.allowReply(f, float64(beyond), now) {
			return DropReplyLimit
		}
		f.free -= size - beyond
		f.extra -= beyond
		f.replied = true
		if f.proof != nil {
			f.proof.reply(payload, t.id, &t.shared.seen)
			if f.proof.quic.outbound(payload) {
				t.prove(f, now)
			}
		}
	}
	return Pass
}

// allowReply takes bytes from the client address's allowance and the edge's.
func (s *Shared) allowReply(f *flow, bytes float64, now time.Time) bool {
	f.client.mu.Lock()
	spent, rate := &f.client.replies, s.limits.Reply
	if f.trust == again {
		spent, rate = &f.client.again, s.limits.ReplyAgain
	}
	ok := spent.take(rate, bytes, now)
	f.client.mu.Unlock()
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replies.take(s.limits.ReplyAll, bytes, now)
}

// proofBase is what a flow's proof holds beside the client's bytes: its tokens.
const proofBase = 4 * proofReplies * (tokenHead + tokenTail)

func (s *Shared) holdProof(size int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proofs+size > s.limits.ProofBytes {
		return false
	}
	s.proofs += size
	return true
}

func (t *Table) idle(of trust) time.Duration {
	if of == once {
		return t.limits.IdleFirstPacket
	}
	return t.limits.Idle
}

func (t *Table) dropProof(f *flow) {
	if f.proof != nil {
		t.shared.holdProof(-f.proof.held)
		f.proof = nil
	}
}

func (t *Table) drop(f *flow, now time.Time) {
	t.lists[f.trust].remove(f)
	delete(t.flows, f.address)
	t.dropProof(f)
	t.shared.leave(f.client, now)
}

func (t *Table) expire(now time.Time) {
	for of := range trusts {
		for f := t.lists[of].oldest; f != nil && now.Sub(f.last) > t.idle(of); f = t.lists[of].oldest {
			t.drop(f, now)
		}
	}
}

// Proven lists the clients that proved they receive our replies; Trust gives them to the table that replaces this one
// (an edge restart), which never sees the exchange that proved them.
func (t *Table) Proven() []netip.AddrPort {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []netip.AddrPort
	for f := t.lists[proven].oldest; f != nil; f = f.newer {
		out = append(out, f.address)
	}
	return out
}

func (t *Table) Trust(clients []netip.AddrPort, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.known = make(map[netip.AddrPort]time.Time, len(clients))
	for _, client := range clients {
		t.known[client] = now.Add(t.limits.Idle)
		if f := t.flows[client]; f != nil && f.trust != proven {
			t.prove(f, now)
		}
	}
}

// prove moves a flow to the proven ones. Caller holds t.mu.
func (t *Table) prove(f *flow, now time.Time) {
	t.lists[f.trust].remove(f)
	f.trust, f.last = proven, now // the list stays ordered by last use
	t.lists[proven].push(f)
	t.dropProof(f)
}

// SetIdle changes how long a client that sent again may be silent.
func (t *Table) SetIdle(idle time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.limits.Idle, t.limits.IdleFirstPacket = idle, min(idle, t.shared.limits.IdleFirstPacket)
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
