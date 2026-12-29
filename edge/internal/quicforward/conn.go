// Package quicforward passes HTTP/3 visitors to the edge that holds their name. The visitor's QUIC connection, and its TLS, end at the
// holder: this edge reads only the server name of the first packets, as anyone on the way can, and then moves packets.
//
// Every connection of one name to one holder shares a channel (udpflow) of the edges' link. A connection's first packets are
// recognised by the ID the client chose, all later ones by the ID the holder gave it (IDs): so a client may change its address and
// its connection IDs. Prior art: the IETF's QUIC-LB draft for the IDs; mholt/caddy-l4 (modules/l4quic) and go-gost/quic-dissector for
// reading the name.
package quicforward

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go"
	"golang.org/x/net/ipv4"
)

var errBadIDs = errors.New("invalid connection ID key")

// Bounds of what a visitor who has proven nothing can make this edge keep.
const (
	maxPending      = 1024 // clients whose ClientHello is not complete
	maxHeldPackets  = 8    // of one of them
	pendingFor      = time.Second
	maxFirst        = 16384 // connections whose first packets are remembered
	firstFor        = 10 * time.Second
	maxRoutes       = 4096
	maxOpening      = 64
	maxQueued       = 64 // packets that wait for a channel to open
	failedFor       = 5 * time.Second
	reopenAfter     = 10 * time.Second // a route is left for a better holder no sooner
	datagramRetry   = time.Minute      // a channel on the slower stream is replaced after this
	routeIdle       = 3 * time.Minute  // over the HTTP/3 server's idle timeout
	drainQuiet      = time.Second
	sweepEvery      = time.Second
	maxVisitorBytes = 1500
)

// Mesh is the links to the other edges (forward.Mesh).
type Mesh interface {
	// QUICHolders lists, best first, the processes that serve host now.
	QUICHolders(host string) []forward.Source
	// ForwardQUIC opens a channel to a holder of host, which gives its connections IDs with key and mark (NewIDs).
	ForwardQUIC(ctx context.Context, host string, key, mark []byte, handler udpflow.Handler) (*udpflow.Channel, forward.Source, error)
}

type Config struct {
	Mesh Mesh
	// ServerName reads a TLS record with a ClientHello; Elsewhere reports whether another edge should serve a name. Both read memory only.
	ServerName func(record []byte) (string, error)
	Elsewhere  func(host string) bool
}

type batchReader interface {
	ReadBatch(ms []ipv4.Message, flags int) (int, error)
}

// Conn is the public UDP socket of an edge. It takes the packets of visitors other edges serve; the QUIC server that reads from it
// sees the rest.
type Conn struct {
	quic.OOBCapablePacketConn
	cfg    Config
	batch  batchReader
	key    []byte
	block  cipher.Block
	ctx    context.Context
	stop   context.CancelFunc
	replay []packet // held packets that turned out to be for this edge; only the reader uses it

	mu       sync.Mutex
	draining bool
	marks    map[mark]*route
	hosts    map[string]*route
	first    map[firstKey]*firstPackets
	pending  int
	opening  int
	clients  clients
	lastUsed time.Time
}

type packet struct {
	data, oob []byte
	addr      *net.UDPAddr
}

// firstKey is a connection as its client starts it.
type firstKey struct {
	client netip.AddrPort
	id     string
}

type firstPackets struct {
	at     time.Time
	frames []cryptoFrame
	held   []packet
	naming bool // its name is being looked up: the sweep and evictPending leave it
	// decided: route takes the connection, or this edge does when it is nil.
	decided bool
	route   *route
}

// route is the way to one name's holder.
type route struct {
	host     string
	mark     mark
	holder   forward.Source
	started  time.Time
	used     time.Time
	failedAt time.Time
	queue    []queued
	channel  *udpflow.Channel // nil while it opens
}

type queued struct {
	client netip.AddrPort
	data   []byte
}

// New takes over reading conn; Close closes it.
func New(conn quic.OOBCapablePacketConn, cfg Config) (*Conn, error) {
	key := make([]byte, aes.BlockSize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	c := &Conn{OOBCapablePacketConn: conn, cfg: cfg, batch: ipv4.NewPacketConn(conn), key: key, block: block,
		marks: map[mark]*route{}, hosts: map[string]*route{}, first: map[firstKey]*firstPackets{}, clients: clients{}}
	c.ctx, c.stop = context.WithCancel(context.Background())
	go func() {
		defer safego.Report()
		c.sweepLoop()
	}()
	return c, nil
}

func (c *Conn) Close() error {
	c.stop()
	return c.OOBCapablePacketConn.Close()
}

// Drain takes no new connections for other edges and returns once the open ones are quiet, or with ctx.
func (c *Conn) Drain(ctx context.Context) {
	c.mu.Lock()
	c.draining = true
	c.mu.Unlock()
	for {
		c.mu.Lock()
		quiet := len(c.marks) == 0 || time.Since(c.lastUsed) > drainQuiet
		c.mu.Unlock()
		if quiet {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(drainQuiet / 10):
		}
	}
}

// ReadBatch is how quic-go reads a socket. It returns only packets for this edge's own server.
func (c *Conn) ReadBatch(ms []ipv4.Message, flags int) (int, error) {
	for {
		if n := c.replayed(ms); n > 0 {
			return n, nil
		}
		n, err := c.batch.ReadBatch(ms, flags)
		if err != nil {
			return 0, err
		}
		kept := 0
		for i := range ms[:n] {
			m := &ms[i]
			addr, ok := m.Addr.(*net.UDPAddr)
			if p := (packet{m.Buffers[0][:m.N], m.OOB[:m.NN], addr}); ok && c.take(p) {
				continue
			}
			if kept != i { // copied: the buffers belong to the reader by their place in ms
				fill(&ms[kept], packet{m.Buffers[0][:m.N], m.OOB[:m.NN], addr})
				ms[kept].Addr = m.Addr
			}
			kept++
		}
		if kept > 0 {
			return kept, nil
		}
	}
}

func (c *Conn) replayed(ms []ipv4.Message) int {
	n := min(len(ms), len(c.replay))
	for i, p := range c.replay[:n] {
		fill(&ms[i], p)
	}
	if c.replay = c.replay[n:]; len(c.replay) == 0 {
		c.replay = nil
	}
	return n
}

func fill(m *ipv4.Message, p packet) {
	m.N, m.NN, m.Addr = copy(m.Buffers[0], p.data), copy(m.OOB, p.oob), p.addr
}

func (p packet) clone() packet {
	return packet{bytes.Clone(p.data), bytes.Clone(p.oob), p.addr}
}

// take reports whether p is not for this edge's server: it was passed on, or is held until its connection's name is known.
func (c *Conn) take(p packet) bool {
	client := clientOf(p.addr)
	if !ValidClient(client) || len(p.data) < 1+idSize {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !isLong(p.data) {
		r := c.routeOf(p.data[1 : 1+idSize])
		return r != nil && c.pass(r, client, p, true, now)
	}
	h, ok := parseLong(p.data)
	if !ok {
		return false
	}
	if r := c.routeOf(h.id); r != nil {
		return c.pass(r, client, p, true, now)
	}
	if len(h.id) < minFirstID || c.draining {
		return false
	}
	key := firstKey{client, string(h.id)}
	f := c.first[key]
	if f != nil && f.decided {
		return f.route != nil && c.pass(f.route, client, p, false, now)
	}
	if !h.initial(p.data[0]) {
		return false
	}
	return c.start(key, p, now)
}

// routeOf is the route of a connection whose ID a holder made.
func (c *Conn) routeOf(id []byte) *route {
	if len(id) != idSize || len(c.marks) == 0 {
		return nil
	}
	return c.marks[markOf(c.block, id)]
}

// start reads a client's first packets until they tell the name. Caller holds c.mu, which is free while p is decrypted and its name
// looked up: only the one reader of the socket adds and decides connections.
func (c *Conn) start(key firstKey, p packet, now time.Time) bool {
	c.mu.Unlock()
	frames, err := initialFrames(p.data)
	c.mu.Lock()
	f := c.first[key]
	if f == nil {
		f = &firstPackets{at: now}
	}
	var record []byte
	if err == nil {
		f.frames = append(f.frames, frames...)
		record = helloRecord(f.frames)
	}
	if err == nil && record == nil { // more of it is in another packet
		if len(f.held) == 0 {
			if c.pending >= maxPending {
				c.evictPending()
			}
			c.first[key] = f
			c.pending++
		} else if len(f.held) == maxHeldPackets {
			c.replay = append(c.replay, f.held...)
			c.decide(key, f, nil)
			return false
		}
		f.held = append(f.held, p.clone())
		return true
	}
	var r *route
	if err == nil {
		f.naming = true
		c.mu.Unlock()
		host, nameErr := c.cfg.ServerName(record)
		elsewhere := nameErr == nil && c.cfg.Elsewhere(host)
		c.mu.Lock()
		f.naming = false
		if elsewhere {
			r = c.routeTo(host, now)
		}
	}
	held := f.held
	c.decide(key, f, r)
	if r == nil {
		c.replay = append(c.replay, held...)
		return false
	}
	for _, h := range held {
		c.pass(r, key.client, h, false, now)
	}
	return c.pass(r, key.client, p, false, now)
}

// evictPending makes room for a client: the packets of an honest one follow each other at once, so a flood of half-sent first packets
// rarely hits it.
func (c *Conn) evictPending() {
	for key, f := range c.first {
		if !f.decided && !f.naming {
			delete(c.first, key)
			c.pending--
			return
		}
	}
}

// decide records who takes a connection, for the packets its client still sends to the ID it chose.
func (c *Conn) decide(key firstKey, f *firstPackets, r *route) {
	split := len(f.held) > 0
	if split {
		c.pending--
	}
	if len(c.first) >= maxFirst || r == nil && !split {
		delete(c.first, key) // read again when it is sent again
		return
	}
	*f = firstPackets{at: f.at, decided: true, route: r}
	c.first[key] = f
}

// routeTo is the route for a new connection to host, nil when none can be had now.
func (c *Conn) routeTo(host string, now time.Time) *route {
	holders := c.cfg.Mesh.QUICHolders(host)
	if len(holders) == 0 {
		return nil
	}
	r := c.hosts[host]
	if r != nil && !r.failedAt.IsZero() {
		if now.Sub(r.failedAt) < failedFor {
			return nil
		}
		r = nil
	}
	if r != nil && (r.channel == nil || r.serves(holders, now)) {
		return r
	}
	if len(c.marks) >= maxRoutes || c.opening >= maxOpening {
		return nil
	}
	r = &route{host: host, started: now, used: now}
	_, _ = rand.Read(r.mark[:]) // never fails
	c.hosts[host], c.marks[r.mark] = r, r
	c.opening++
	go func() {
		defer safego.Report()
		c.open(r)
	}()
	return r
}

// serves reports whether a new connection should still take r, whose channel is open.
func (r *route) serves(holders []forward.Source, now time.Time) bool {
	age := now.Sub(r.started)
	if !r.channel.Datagrams() && age > datagramRetry {
		return false
	}
	return r.holder == holders[0] || age < reopenAfter && slices.Contains(holders, r.holder)
}

// open opens r's channel and forgets r when the channel ends.
func (c *Conn) open(r *route) {
	channel, holder, err := c.cfg.Mesh.ForwardQUIC(c.ctx, r.host, c.key, r.mark[:], func(client netip.AddrPort, data []byte) { c.reply(r, client, data) })
	c.mu.Lock()
	c.opening--
	if err != nil {
		r.failedAt, r.queue = time.Now(), nil
		delete(c.marks, r.mark)
		c.mu.Unlock()
		return
	}
	r.channel, r.holder = channel, holder
	for _, q := range r.queue {
		channel.Send(q.client, q.data)
	}
	r.queue = nil
	c.mu.Unlock()
	select {
	case <-channel.Done():
	case <-c.ctx.Done():
		_ = channel.Close()
	}
	c.mu.Lock()
	c.forget(r)
	c.mu.Unlock()
}

// forget ends r. Its connections end with their clients' idle timeout. Caller holds c.mu.
func (c *Conn) forget(r *route) {
	delete(c.marks, r.mark)
	if c.hosts[r.host] == r {
		delete(c.hosts, r.host)
	}
}

// pass sends p to r's holder. It is false when r is gone, so that this edge's server refuses the connection at once. known: the
// packet carries an ID the holder made.
func (c *Conn) pass(r *route, client netip.AddrPort, p packet, known bool, now time.Time) bool {
	if c.marks[r.mark] != r {
		return false
	}
	c.clients.received(client, r, p, known, now)
	r.used, c.lastUsed = now, now
	if r.channel != nil {
		r.channel.Send(client, p.data)
	} else if len(r.queue) < maxQueued {
		r.queue = append(r.queue, queued{client, bytes.Clone(p.data)})
	}
	return true
}

// reply sends a holder's packet to its client from the address the client used.
func (c *Conn) reply(r *route, client netip.AddrPort, data []byte) {
	now := time.Now()
	c.mu.Lock()
	from, ok := c.clients.reply(client, r, len(data), now)
	if ok {
		r.used, c.lastUsed = now, now
	}
	c.mu.Unlock()
	if ok && len(data) <= maxVisitorBytes {
		_, _, _ = c.WriteMsgUDP(data, from, net.UDPAddrFromAddrPort(client))
	}
}

func (c *Conn) sweepLoop() {
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case now := <-ticker.C:
			c.sweep(now)
		}
	}
}

func (c *Conn) sweep(now time.Time) {
	var idle []*udpflow.Channel
	c.mu.Lock()
	for key, f := range c.first {
		if f.decided && now.Sub(f.at) > firstFor {
			delete(c.first, key)
		} else if !f.decided && !f.naming && now.Sub(f.at) > pendingFor {
			delete(c.first, key)
			c.pending--
		}
	}
	for host, r := range c.hosts {
		if !r.failedAt.IsZero() && now.Sub(r.failedAt) > failedFor {
			delete(c.hosts, host)
		}
	}
	for _, r := range c.marks {
		if r.channel != nil && now.Sub(r.used) > routeIdle {
			idle = append(idle, r.channel)
		}
	}
	c.clients.expire(now)
	c.mu.Unlock()
	for _, channel := range idle {
		_ = channel.Close() // open forgets the route
	}
}

func clientOf(addr *net.UDPAddr) netip.AddrPort {
	a := addr.AddrPort()
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

// ValidClient refuses addresses no answer may go to.
func ValidClient(client netip.AddrPort) bool {
	a := client.Addr()
	return client.Port() != 0 && a.IsValid() && a.Zone() == "" && !a.IsUnspecified() && !a.IsMulticast() && !a.IsLinkLocalUnicast() && a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}
