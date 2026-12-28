package forward

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// admitter is what the Injector offers for a hostname key: the server name inside a ClientHello (the edgehttp
// inspection) and whether this node can serve that name now, answered before the visitor is acknowledged.
type admitter interface {
	ServerName(hello []byte) (string, error)
	Admit(name string) error
}

// serveForward is the holder side of a forwarded visitor. The peer is authenticated by its link and must still be in
// the current peer directory; the Open must name that peer, carry hop 1 and a key this node serves. A hostname Open
// carries the visitor's ClientHello: the node acks only after its SNI equals the key and the listener's own
// authority says it serves the name, so a refusal still reaches the forwarder in time to try the next holder.
// The visitor address is trusted as the client address for the owner's IP rules only because it comes from a peer
// that passed both checks and is a routable address (attestedVisitor); the forwarder takes it from the visitor
// socket, never from a header.
func (m *Mesh) serveForward(ctx context.Context, l *link, st *yamux.Stream) {
	var open nodemesh.Open
	refuse := func(reason string) { refuseStream(st, reason) }
	if err := m.readOpen(st, &open); err != nil {
		refuse(nodemesh.RefusalBadRequest)
		return
	}
	if open.Hop != nodemesh.ForwardHop {
		m.loopRefused.Add(1)
		m.outcome(OutcomeLoopRefused)
		refuse(nodemesh.RefusalLoop)
		return
	}
	visitor, ok := m.attestedVisitor(l, open.Visitor)
	if open.Validate() != nil || open.From != l.peer.NodeID || !ok || strings.HasPrefix(open.Name, nodemesh.WildcardPrefix) {
		refuse(nodemesh.RefusalBadRequest)
		return
	}
	// The link outlives a directory change: the peer must be in the set as it is now, not only at the handshake.
	if !m.PeerCurrent(l.peer) {
		refuse(nodemesh.RefusalNotHolder)
		return
	}
	// The workspace comes before anything that tells whether this node knows the name.
	release, refusal := m.admitShared(ctx, l, open.Name, st)
	if refusal != "" {
		refuse(refusal)
		return
	}
	if err := m.admitName(open); err != nil {
		release()
		refuse(refusalFor(err))
		return
	}
	gate := make(chan struct{})
	conn := newStreamConn(st, attestedAddr{l.remote}, visitor, gate, release)
	if err := m.inject(conn, open.Name, visitor); err != nil {
		refuse(refusalFor(err))
		_ = conn.Close() // releases the per-peer slot
		return
	}
	_ = st.SetWriteDeadline(time.Now().Add(writeDeadline))
	if err := nodemesh.WriteMessage(st, nodemesh.OpenAck{OK: true}); err != nil {
		_ = conn.Close()
		return
	}
	_ = st.SetWriteDeadline(time.Time{})
	m.accepted.Add(1)
	close(gate)
}

// admitShared takes a slot for a forward of key from l's peer (admitInbound), and refuses one of a workspace the two nodes do not both
// serve (mayForward). The stream ends when that changes.
func (m *Mesh) admitShared(ctx context.Context, l *link, key string, st *yamux.Stream) (release func(), refusal string) {
	slot, ok := m.admitInbound(l)
	if !ok {
		return nil, nodemesh.RefusalBusy
	}
	if m.mayForward(ctx, l.peer.NodeID, key) {
		if unshare, ok := m.share(l.peer.NodeID, key, func() { _ = st.Reset() }); ok {
			return func() { unshare(); slot() }, ""
		}
	}
	slot()
	return nil, nodemesh.RefusalNotHolder
}

// admitInbound takes one of the MaxStreamsPerPeer slots of l's peer node and returns the func that gives it back, or
// false when the peer already holds them all. The count is the node's over every link it has here, not the link's: a
// duplicate link (both sides dial at start) or a replacement link must not give the peer the cap again. l.active stays
// the link's own count, which a draining duplicate waits on.
func (m *Mesh) admitInbound(l *link) (release func(), ok bool) {
	m.mu.Lock()
	peer := m.inbound[l.peer.NodeID]
	if peer == nil {
		peer = new(atomic.Int64)
		m.inbound[l.peer.NodeID] = peer
	}
	m.mu.Unlock()
	if peer.Add(1) > int64(m.cfg.MaxStreamsPerPeer) {
		peer.Add(-1)
		return nil, false
	}
	l.active.Add(1)
	return func() { l.active.Add(-1); peer.Add(-1) }, true
}

// attestedAddr is the local address of a forwarded visitor's connection. Its RemoteAddr was attested by the link, so
// the HTTP layer reads the client address from it and never from forwarding headers (edgehttp.Policy.clientIP).
type attestedAddr struct{ net.Addr }

// AttestedVisitor marks the connection whose RemoteAddr a verified peer attested.
func (attestedAddr) AttestedVisitor() {}

// admitName is the holder's pre-ack decision for the Open's key: nil, or why this node will not serve it.
func (m *Mesh) admitName(open nodemesh.Open) error {
	if _, tcp := nodemesh.ParseTCPKey(open.Name); tcp {
		if !m.holds(open.Name) {
			return errNotHeld
		}
		return nil
	}
	a, ok := m.cfg.Injector.(admitter)
	if !ok || len(open.Hello) == 0 {
		return errNotHeld
	}
	if sni, err := a.ServerName(open.Hello); err != nil || sni != open.Name {
		return errNotHeld
	}
	return m.admitHost(a, open.Name)
}

func (m *Mesh) admitHost(a admitter, host string) error {
	err := a.Admit(host)
	// Announced (its carrier is attached) but not served yet: not_holder would make the forwarder forget this node until
	// it announces the name again, which it never does while the carrier stays (12-17 eu-1: one early refusal, then
	// every forward of a Live temporary tunnel failed with 503 although this holder served it seconds later).
	// holds re-reads at most every 5 ms; Held's authority read is the held snapshot (control.IngressAuthority.snapshotFor).
	if err != nil && !errors.Is(err, ErrDraining) && !errors.Is(err, ErrBusy) && m.holds(host) {
		return errNotReady
	}
	return err
}

var (
	errNotHeld  = errors.New("this node does not hold the name")
	errNotReady = errors.New("this node holds the name's carrier but does not serve the name yet")
)

// attestedVisitor validates the visitor address a peer claims: a unicast address that is neither this link's nor the
// forwarder's own (those name the nodes, never a visitor). IPv4-mapped addresses are normalised.
func (m *Mesh) attestedVisitor(l *link, claimed string) (*net.TCPAddr, bool) {
	ap, err := netip.ParseAddrPort(claimed)
	if err != nil || ap.Port() == 0 {
		return nil, false
	}
	ip := ap.Addr().Unmap().WithZone("")
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, ap.Port())), visitorAddress(ip, l.nodeAddresses())
}

func visitorAddress(ip netip.Addr, nodes []netip.Addr) bool {
	return ip.IsValid() && !ip.IsUnspecified() && !ip.IsLoopback() && !ip.IsMulticast() && !ip.IsLinkLocalUnicast() && !slices.Contains(nodes, ip)
}

// nodeAddresses are the addresses of the link's two ends.
func (l *link) nodeAddresses() []netip.Addr {
	var nodes []netip.Addr
	for _, own := range []net.Addr{l.remote, l.sess.LocalAddr()} {
		if own == nil {
			continue
		}
		if o, err := netip.ParseAddrPort(own.String()); err == nil {
			nodes = append(nodes, o.Addr().Unmap())
		}
	}
	return nodes
}

func (m *Mesh) inject(conn net.Conn, key string, visitor net.Addr) error {
	if port, ok := nodemesh.ParseTCPKey(key); ok {
		if m.cfg.TCPInjector == nil {
			return errors.New("raw TCP forwarding is not available on this node")
		}
		return m.cfg.TCPInjector.InjectTCP(conn, port)
	}
	return m.cfg.Injector.Inject(conn, visitor)
}

func refusalFor(err error) string {
	switch {
	case errors.Is(err, ErrDraining):
		return nodemesh.RefusalDraining
	case errors.Is(err, ErrBusy):
		return nodemesh.RefusalBusy
	case errors.Is(err, errNotReady):
		return nodemesh.RefusalNotReady
	}
	return nodemesh.RefusalNotHolder
}
