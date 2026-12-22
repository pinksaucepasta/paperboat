// Package udplink keeps the channel to one private UDP target open while its packets flow. Every packet names its local
// client, so one link serves all of them; it remembers only who sent, because an answer may go nowhere else.
package udplink

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// Packets is one open, admitted channel. The machine ends it when access is revoked.
type Packets interface {
	Send(client netip.AddrPort, payload []byte)
	Done() <-chan struct{}
	Close() error
}

// Open obtains access and opens a channel; handler takes the answers.
type Open func(ctx context.Context, handler udpflow.Handler) (Packets, error)

const (
	// pendingPackets wait for the channel; a client repeats what is lost beyond them.
	pendingPackets = 64
	openTimeout    = 30 * time.Second
	// maxClients may be answered at once; beyond them the longest silent is forgotten.
	maxClients = 4096
)

// Variables for tests.
var (
	retryAfter = 5 * time.Second // between tries: packets keep coming, and each try costs a grant
	idleAfter  = udpflow.DefaultLimits().Idle
)

type packet struct {
	client  netip.AddrPort
	payload []byte
}

// Link opens its channel on the first packet, another when that one ended, and closes it after silence.
type Link struct {
	ctx     context.Context
	cancel  context.CancelFunc
	open    Open
	handler udpflow.Handler
	failed  func(error)

	mu      sync.Mutex
	current Packets
	opening bool
	failing bool
	pending []packet
	retry   time.Time
	last    time.Time                    // a packet either way
	clients map[netip.AddrPort]time.Time // when each last sent
}

// New returns a link that ends with ctx or Close. failed hears the first of a run of failures.
func New(ctx context.Context, open Open, handler udpflow.Handler, failed func(error)) *Link {
	l := &Link{open: open, handler: handler, failed: failed, clients: map[netip.AddrPort]time.Time{}}
	l.ctx, l.cancel = context.WithCancel(ctx)
	return l
}

// Send carries one packet of a local client. It never blocks; what cannot be carried is lost, as on any network.
func (l *Link) Send(client netip.AddrPort, payload []byte) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	l.last = now
	l.remember(client, now)
	if l.current != nil && ended(l.current) {
		l.current = nil
	}
	if l.current == nil && !l.opening && !now.Before(l.retry) {
		l.opening = true
		go l.connect()
	}
	switch {
	case l.current != nil:
		l.current.Send(client, payload)
	case l.opening && len(l.pending) < pendingPackets && len(payload) <= udpflow.MaxPacket:
		l.pending = append(l.pending, packet{client, append([]byte(nil), payload...)})
	}
}

// remember lets client be answered for idleAfter. The other machine names the client of every answer, so without this it
// could send to any port of this computer; and only sending counts, so it cannot keep a port open that another program
// has taken since. Held under l.mu.
func (l *Link) remember(client netip.AddrPort, now time.Time) {
	if _, known := l.clients[client]; !known && len(l.clients) >= maxClients {
		var silent netip.AddrPort
		for other, sent := range l.clients {
			if now.Sub(sent) >= idleAfter {
				delete(l.clients, other)
			} else if !silent.IsValid() || sent.Before(l.clients[silent]) {
				silent = other
			}
		}
		if len(l.clients) >= maxClients {
			delete(l.clients, silent)
		}
	}
	l.clients[client] = now
}

func ended(p Packets) bool {
	select {
	case <-p.Done():
		return true
	default:
		return false
	}
}

func (l *Link) connect() {
	defer safego.Report()
	ctx, cancel := context.WithTimeout(l.ctx, openTimeout)
	defer cancel()
	packets, err := l.open(ctx, func(client netip.AddrPort, payload []byte) {
		now := time.Now()
		l.mu.Lock()
		sent, known := l.clients[client]
		known = known && now.Sub(sent) < idleAfter
		if known {
			l.last = now
		}
		l.mu.Unlock()
		if known {
			l.handler(client, payload)
		}
	})
	l.mu.Lock()
	l.opening = false
	pending := l.pending
	l.pending = nil
	if err == nil && l.ctx.Err() != nil {
		l.mu.Unlock()
		_ = packets.Close()
		return
	}
	if err != nil {
		l.retry = time.Now().Add(retryAfter)
		report := !l.failing && l.ctx.Err() == nil
		l.failing = true
		l.mu.Unlock()
		if report && l.failed != nil {
			l.failed(err)
		}
		return
	}
	l.failing = false
	l.current = packets
	l.retry = time.Now().Add(retryAfter) // a channel that ends at once is not reopened for every packet either
	for _, p := range pending {
		packets.Send(p.client, p.payload)
	}
	l.mu.Unlock()
	l.watch(packets)
}

// watch closes packets with the link or after silence.
func (l *Link) watch(packets Packets) {
	defer packets.Close()
	for {
		l.mu.Lock()
		left := idleAfter - time.Since(l.last)
		l.mu.Unlock()
		if left <= 0 {
			return
		}
		timer := time.NewTimer(left)
		select {
		case <-packets.Done():
			timer.Stop()
			return
		case <-l.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Close ends the link and its channel.
func (l *Link) Close() { l.cancel() }
