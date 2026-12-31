package forward

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// link is one authenticated yamux session to a peer. Either side opens streams: a watch stream each way, and one
// forward stream per forwarded visitor.
type link struct {
	peer   nodemesh.Peer
	sess   *yamux.Session
	remote net.Addr
	dialer string // node id that dialled the link
	// instance is the peer process's random id from the link hello: a node has one per running edge process.
	instance string
	started  time.Time
	// notAfter is when the peer's certificate expires; the link ends then and the dial loop reconnects (zero: none).
	notAfter time.Time
	active   atomic.Int64 // inbound forwarded visitors
	outbound atomic.Int64 // visitors this node forwarded over it, still open
}

// errLinkRefused: install did not keep the link (the mesh stopped, or the peer left the directory or changed while
// the handshake ran).
var errLinkRefused = errors.New("link not installed: mesh stopped or peer no longer in the directory")

// liveLink is the newest open link to node id, whichever of its processes.
func (m *Mesh) liveLink(id string) *link {
	m.mu.Lock()
	defer m.mu.Unlock()
	var newest *link
	for src, l := range m.links {
		if src.Node == id && !l.sess.IsClosed() && (newest == nil || l.started.After(newest.started)) {
			newest = l
		}
	}
	return newest
}

// connect returns a live link to p, dialling one if none is up. A released mesh dials no new link.
func (m *Mesh) connect(ctx context.Context, p nodemesh.Peer) (*link, error) {
	if l := m.liveLink(p.NodeID); l != nil {
		return l, nil
	}
	// One dial per peer at a time: two of ours racing would each install at a different end.
	lock := m.dialLock(p.NodeID)
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-lock }()
	if l := m.liveLink(p.NodeID); l != nil {
		return l, nil
	}
	if m.released.Load() {
		return nil, ErrStopped
	}
	return m.dial(ctx, p)
}

func (m *Mesh) dialLock(id string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dialing[id] == nil {
		m.dialing[id] = make(chan struct{}, 1)
	}
	return m.dialing[id]
}

// linkHello is the first stream of a link: each side names its process instance.
type linkHello struct {
	Instance string `json:"instance"`
}

// hello exchanges process instances on the link's first stream; ctx bounds it by closing the session.
func (m *Mesh) hello(ctx context.Context, sess *yamux.Session, dialer bool) (string, error) {
	defer context.AfterFunc(ctx, func() { _ = sess.Close() })()
	var st *yamux.Stream
	var err error
	if dialer {
		st, err = sess.OpenStream(ctx)
	} else {
		st, err = sess.AcceptStream()
	}
	if err != nil {
		return "", err
	}
	defer st.Close()
	var peer linkHello
	if err = nodemesh.WriteMessage(st, linkHello{Instance: m.instance}); err == nil {
		err = nodemesh.ReadMessage(st, &peer)
	}
	if err == nil && (peer.Instance == "" || len(peer.Instance) > 64) {
		err = errors.New("peer sent an invalid process instance")
	}
	return peer.Instance, err
}

func (m *Mesh) dial(ctx context.Context, p nodemesh.Peer) (*link, error) {
	ctx, done := m.track(ctx, &pendingHandshake{peer: p, dial: true})
	defer done()
	conf, err := nodemesh.ClientTLS(m.cfg.Certificate, nodemesh.EdgeForwardALPN, p)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	raw, err := m.cfg.Dial(dctx, "tcp", p.Address())
	if err != nil {
		return nil, fmt.Errorf("dial peer %s: %w", p.NodeID, err)
	}
	conn := tls.Client(raw, conf)
	if err := conn.HandshakeContext(dctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("handshake with peer %s: %w", p.NodeID, err)
	}
	if conn.ConnectionState().NegotiatedProtocol != nodemesh.EdgeForwardALPN {
		_ = raw.Close()
		return nil, fmt.Errorf("peer %s does not speak the node link", p.NodeID)
	}
	sess, err := yamux.Client(conn, m.yamuxConfig(), nil)
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	// TLS 1.3 completes the client side before the server checked our certificate: the hello's answer proves it
	// accepted us.
	instance, err := m.hello(dctx, sess, true)
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("peer %s refused the link: %w", p.NodeID, err)
	}
	l := &link{peer: p, sess: sess, remote: raw.RemoteAddr(), dialer: m.cfg.NodeID, instance: instance, started: time.Now(), notAfter: certEnd(conn)}
	won, installed := m.install(l)
	if !installed && won == l {
		return nil, errLinkRefused
	}
	return won, nil
}

// Accept takes an inbound node link: conn is a connection whose ClientHello offered the node-link ALPN (replayed
// from the listener's inspection). It owns conn once it returns nil.
func (m *Mesh) Accept(conn net.Conn) error {
	// Under m.mu, as every m.wg.Go after Start: Stop cancels m.ctx under it before m.wg.Wait, so no goroutine is
	// added once the wait may have begun (a WaitGroup Add racing its Wait).
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx := m.ctx
	if ctx == nil || ctx.Err() != nil || m.released.Load() {
		return ErrStopped
	}
	select {
	case m.handshakes <- struct{}{}:
	default:
		return ErrBusy
	}
	m.wg.Go(func() {
		defer func() { <-m.handshakes }()
		if err := m.accept(ctx, conn); err != nil {
			_ = conn.Close()
		}
	})
	return nil
}

func (m *Mesh) accept(ctx context.Context, raw net.Conn) error {
	h := &pendingHandshake{}
	ctx, done := m.track(ctx, h)
	defer done()
	conf := nodemesh.ServerTLS(m.cfg.Certificate, nodemesh.EdgeForwardALPN, m.peerSet)
	verify := conf.VerifyPeerCertificate
	conf.VerifyPeerCertificate = func(raw [][]byte, chains [][]*x509.Certificate) error {
		if err := verify(raw, chains); err != nil {
			return err
		}
		leaf, err := x509.ParseCertificate(raw[0]) // verify parsed it already
		if err != nil {
			return nodemesh.ErrPeerUnknown
		}
		m.mu.Lock()
		h.pin = nodemesh.SPKIPin(leaf)
		m.mu.Unlock()
		return nil
	}
	conn := tls.Server(raw, conf)
	hctx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	if err := conn.HandshakeContext(hctx); err != nil {
		return err
	}
	peer, ok := nodemesh.PeerOf(conn.ConnectionState(), m.peerSet())
	if !ok {
		return nodemesh.ErrPeerUnknown
	}
	sess, err := yamux.Server(conn, m.yamuxConfig(), nil)
	if err != nil {
		return err
	}
	instance, err := m.hello(hctx, sess, false)
	if err != nil {
		_ = sess.Close()
		return err
	}
	l := &link{peer: peer, sess: sess, remote: raw.RemoteAddr(), dialer: peer.NodeID, instance: instance, started: time.Now(), notAfter: certEnd(conn)}
	if won, installed := m.install(l); !installed && won == l { // a losing duplicate is kept until it drains
		return errors.New("link not installed: peer already linked, no longer in the directory, or mesh stopped")
	}
	return nil
}

// install makes l the link to its peer's process, if the peer is still in the current directory with the pin, address
// and process epoch l was made with: the check runs under the lock applyPeers also takes, so a handshake that began
// before a peer was removed or rekeyed cannot install after.
//
// Links are kept per process instance: during an edge swap the old and the new process of a node each keep their own
// link and announce their own holdings, and neither refuses the other, as Tailscale's DERP server keeps every
// connection of a key (derpserver.go dupClientSet, registerClient). Only two links to the same instance, dialled from
// both sides at once, are a duplicate: the link the lower node id dialled wins on both sides.
func (m *Mesh) install(l *link) (*link, bool) {
	key := Source{Node: l.peer.NodeID, Instance: l.instance}
	m.mu.Lock()
	if cur, ok := m.peerSet().Lookup(l.peer.NodeID); !ok || !peerMatches(cur, l.peer) {
		m.mu.Unlock()
		_ = l.sess.Close()
		return l, false
	}
	if m.ctx == nil || m.ctx.Err() != nil || m.released.Load() {
		m.mu.Unlock()
		_ = l.sess.Close()
		return l, false
	}
	ctx := m.ctx
	old := m.links[key]
	if old != nil && !old.sess.IsClosed() {
		lower := min(m.cfg.NodeID, l.peer.NodeID)
		// A second link from the same dialer is its redial: a dialer redials only once its old link died, so the old one
		// here is half-open and the new one wins at once (it may already carry the dialer's visitors). Keeping the old
		// one stalled recovery until it was noticed dead (TestForwardIdleLinkReconnects).
		if l.dialer != old.dialer && (l.dialer != lower || old.dialer == lower) {
			// Dialled from both sides at once: the peer may have installed l first and forwarded visitors over it:
			// serve them, then close it.
			m.wg.Go(func() { m.runLink(ctx, l) })
			m.drain(ctx, l)
			if old.dialer == m.cfg.NodeID {
				// The peer dials us only when it has no live link: ours may be half-open (dead at the peer). Check it
				// now instead of waiting for keepalive, so the peer's next dial is installed.
				m.wg.Go(func() { probeLink(old) })
			}
			surplus := m.surplusLinks(l.peer.NodeID)
			m.mu.Unlock()
			for _, link := range surplus {
				_ = link.sess.Close()
			}
			return old, false
		}
	}
	if old != nil { // a duplicate's half-sent snapshot must not survive into the kept link's; a complete one stays
		m.dir.DropPartial(key)
	}
	m.links[key] = l
	m.wg.Go(func() { m.runLink(ctx, l) })
	if old != nil {
		m.drain(ctx, old)
	}
	surplus := m.surplusLinks(l.peer.NodeID)
	m.mu.Unlock()
	for _, old := range surplus {
		_ = old.sess.Close()
	}
	return l, true
}

// maxNodeLinks is how many processes of one node may be linked: the two of an edge swap, and room for ones that died and are not
// noticed yet. The peer names its process itself, so without a bound it could hold any number of links.
const maxNodeLinks = 4

// surplusLinks are node's oldest links over maxNodeLinks, of the kept and of the draining ones, also those that are closing
// already. Caller holds m.mu.
func (m *Mesh) surplusLinks(node string) []*link {
	oldest := func(all iter.Seq[*link]) []*link {
		var links []*link
		for l := range all {
			if l.peer.NodeID == node {
				links = append(links, l)
			}
		}
		slices.SortFunc(links, func(a, b *link) int { return a.started.Compare(b.started) })
		return links[:max(0, len(links)-maxNodeLinks)]
	}
	return append(oldest(maps.Values(m.links)), oldest(maps.Keys(m.draining))...)
}

// drain lets the visitors on l finish and closes it. Caller holds m.mu.
func (m *Mesh) drain(ctx context.Context, l *link) {
	m.draining[l] = true
	m.wg.Go(func() {
		m.drainLink(ctx, l)
		m.mu.Lock()
		delete(m.draining, l)
		m.mu.Unlock()
	})
}

// duplicateDrain bounds how long the losing one of two links to the same process (dialled from both sides at once)
// stays open for the visitors already forwarded over it, either way. Closing it at once cut them (EOF, or the
// forwarder's not-found page) right after a mesh came up: TestMeshSwapZeroFailedForwards failed about 4 in 100.
const duplicateDrain = 30 * time.Second

// duplicateQuiet is how long a losing duplicate must carry no visitor before it closes: the peer may still open one
// on it until it installs the kept link itself, a handshake later.
const duplicateQuiet = time.Second

// probeLink pings l now, as keepalive would on its next round (15 s away), and closes it when the ping fails (no
// answer within yamux's write timeout): it is half-open, and closing it lets linkDown withdraw it so the peer's next
// dial is installed. A live link answers and nothing changes. Ping ends when the link closes, so Stop waits for it.
func probeLink(l *link) {
	if _, err := l.sess.Ping(); err != nil {
		_ = l.sess.Close()
	}
}

// drainLink closes a losing duplicate once no visitor forwarded over it in either direction has been open for
// duplicateQuiet, at most
// duplicateDrain, at once when the mesh stops or its peer leaves the directory or changes. It is never current, so
// nothing new is forwarded over it from this side; the peer moves to the kept link when it installs it.
// Prior art: Tailscale DERP keeps a replaced connection of a key serving until it closes (derpserver.go dupClientSet).
func (m *Mesh) drainLink(ctx context.Context, l *link) {
	deadline := time.NewTimer(duplicateDrain)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	quietSince := time.Now()
	for !l.sess.IsClosed() {
		if l.active.Load() > 0 || l.outbound.Load() > 0 {
			quietSince = time.Now()
		} else if time.Since(quietSince) >= duplicateQuiet {
			break
		}
		if cur, ok := m.peerSet().Lookup(l.peer.NodeID); !ok || !peerMatches(cur, l.peer) {
			break
		}
		select {
		case <-deadline.C:
		case <-ctx.Done():
		case <-tick.C:
			continue
		}
		break
	}
	_ = l.sess.Close()
}

// runLink serves one link until it closes: its inbound streams and its outbound watch.
func (m *Mesh) runLink(ctx context.Context, l *link) {
	defer m.linkDown(l)
	if !l.notAfter.IsZero() { // a link never outlives its peer's certificate
		defer time.AfterFunc(time.Until(l.notAfter), func() { _ = l.sess.Close() }).Stop()
	}
	var streams sync.WaitGroup
	if !m.cfg.ByWorkspace {
		streams.Go(func() { m.sendWatch(ctx, l) })
	}
	for {
		st, err := l.sess.AcceptStream()
		if err != nil {
			break
		}
		streams.Go(func() { m.serveStream(ctx, l, st) })
	}
	_ = l.sess.Close()
	streams.Wait()
}

func (m *Mesh) linkDown(l *link) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Only the current link withdraws its process's names, and under the lock: a replacement installs (and starts its
	// watch) only after this returns, so its snapshot cannot be wiped by the old link's teardown.
	key := Source{Node: l.peer.NodeID, Instance: l.instance}
	if m.links[key] == l {
		delete(m.links, key)
		m.dropCompanions(key)
		m.dir.DropLink(key)
	}
}
