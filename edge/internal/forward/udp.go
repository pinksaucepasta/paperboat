package forward

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sync"
	"time"

	"github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go"
)

// UDP between edges: a stream of the peer's link names the port and lives as long as the channel does. The packets
// travel as datagrams of a second connection to the same peer (a companion), QUIC on the peer's public HTTPS port with the
// same certificates and pins as the link. Where UDP between the two is blocked they travel on the stream.

// UDPInjector serves the clients a peer has for a public UDP tunnel this node holds. It refuses with an error before it
// calls accept; once it returns nil it owns stream. trusted are clients whose address the peer has seen proven.
type UDPInjector interface {
	InjectUDP(stream io.ReadWriteCloser, mux *udpflow.Mux, id udpflow.ID, port nodemesh.EntryPort, trusted []netip.AddrPort, accept func() error) error
}

const (
	// companionRetry is how long a peer whose datagram connection failed is not tried again: many ports share the answer.
	companionRetry = 30 * time.Second
	companionIdle  = 30 * time.Second
)

type companionKey struct {
	Source
	inward bool // dialled by the peer
}

type companion struct {
	mux      *udpflow.Mux
	close    func()
	failedAt time.Time
}

// companionHello is the first message each way on a companion's only stream. Target is the peer process the dialer is
// linked to: during an edge swap the old process still answers UDP for the new one, and refuses.
type companionHello struct {
	Instance string `json:"instance"`
	Target   string `json:"target,omitempty"`
}

var errOtherProcess = errors.New("another process of the peer answers its UDP port")

// UDPPorts lists the public UDP ports some peer holds a tunnel for.
func (m *Mesh) UDPPorts() []nodemesh.EntryPort { return m.dir.ports(nodemesh.ParseUDPKey) }

// ForwardUDP opens a channel to a node that holds the UDP tunnel of port. handler takes the replies. ctx bounds only the
// opening. trusted are the clients this node has seen proven, which a holder that just took over could not know.
func (m *Mesh) ForwardUDP(ctx context.Context, port nodemesh.EntryPort, trusted []netip.AddrPort, handler udpflow.Handler) (*udpflow.Channel, error) {
	if len(trusted) > nodemesh.MaxTrustedClients {
		trusted = trusted[len(trusted)-nodemesh.MaxTrustedClients:] // the last ones are the most recently active
	}
	channel, _, err := m.forwardChannel(ctx, channelOpen{key: nodemesh.UDPKey(port), kind: streamUDP, handler: handler, message: func(id string, datagrams bool) any {
		return nodemesh.OpenUDP{V: 1, Entry: port.Entry, Port: port.Port, From: m.cfg.NodeID, Hop: nodemesh.ForwardHop, Channel: id, Datagrams: datagrams, Trusted: trusted}
	}})
	return channel, err
}

// channelOpen is one kind of channel to a holder of key: the message that asks for it.
type channelOpen struct {
	key     string
	kind    byte
	message func(channel string, datagrams bool) any
	handler udpflow.Handler
}

// forwardChannel opens a channel to the best holder that takes it.
func (m *Mesh) forwardChannel(ctx context.Context, open channelOpen) (*udpflow.Channel, Source, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*(m.cfg.DialTimeout+m.cfg.OpenTimeout))
	defer cancel()
	tried := map[Source]bool{}
	var last error
	for round := range 2 {
		if round == 1 {
			m.again(ctx)
		}
		for _, h := range m.dir.Holders(open.key) {
			src := Source{Node: h.NodeID, Instance: h.Instance}
			if tried[src] {
				continue
			}
			tried[src] = true
			l, err := m.linkTo(ctx, h)
			if err != nil {
				last = &Failure{Stage: StageDial, Err: err}
				continue
			}
			mux := m.companionTo(ctx, l)
			channel, err := m.openChannel(ctx, l, mux, h, open)
			if errors.Is(err, udpflow.ErrMode) { // the peer lost the companion we still have
				channel, err = m.openChannel(ctx, l, nil, h, open)
			}
			if err == nil {
				m.outcome(OutcomeForwarded)
				return channel, src, nil
			}
			m.outcome(OutcomeRefused)
			last = &Failure{Stage: StageOpen, Err: err}
		}
	}
	if last == nil {
		return nil, Source{}, &Failure{Stage: StageLookup, Err: ErrNoHolder}
	}
	return nil, Source{}, last
}

func (m *Mesh) openChannel(ctx context.Context, l *link, mux *udpflow.Mux, h Holder, open channelOpen) (*udpflow.Channel, error) {
	ctx, cancel := context.WithTimeout(ctx, m.cfg.OpenTimeout)
	defer cancel()
	st, err := l.sess.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	unshare, ok := m.share(h.NodeID, open.key, func() { _ = st.Reset() })
	if !ok {
		_ = st.Reset()
		return nil, ErrNoHolder
	}
	l.outbound.Add(1) // a draining duplicate waits for it
	stream := &releasedStream{Stream: st, release: func() { unshare(); l.outbound.Add(-1) }}
	_ = st.SetDeadline(time.Now().Add(m.cfg.OpenTimeout))
	id := rand.Text()
	var ack nodemesh.OpenAck
	err = writeStreamKind(st, open.kind)
	if err == nil {
		_ = st.SetWriteDeadline(time.Now().Add(m.cfg.OpenTimeout))
		err = nodemesh.WriteMessage(st, open.message(id, mux != nil))
	}
	if err == nil {
		err = nodemesh.ReadMessage(st, &ack)
	}
	if err == nil && !ack.OK {
		if ack.Refusal == nodemesh.RefusalNotHolder && open.kind == streamUDP {
			m.dir.Refused(open.key, h)
		}
		err = fmt.Errorf("%w: %s", ErrUnavailable, ack.Refusal)
	}
	if err != nil {
		_ = st.Reset()
		_ = stream.Close()
		return nil, err
	}
	channel, err := udpflow.Open(stream, mux, udpflow.IDOf(id), open.handler, func(n int) { m.bytesOut.Add(uint64(n)) })
	if err != nil {
		return nil, err
	}
	_ = st.SetDeadline(time.Time{})
	return channel, nil
}

// serveUDP is the holder side of ForwardUDP, with serveForward's checks of the peer.
func (m *Mesh) serveUDP(ctx context.Context, l *link, st *yamux.Stream) {
	var open nodemesh.OpenUDP
	err := m.readOpen(st, &open)
	port := nodemesh.EntryPort{Entry: open.Entry, Port: open.Port}
	switch {
	case err != nil || open.Validate() != nil || open.From != l.peer.NodeID:
		refuseStream(st, nodemesh.RefusalBadRequest)
		return
	case !m.PeerCurrent(l.peer) || m.cfg.UDPInjector == nil:
		refuseStream(st, nodemesh.RefusalNotHolder)
		return
	}
	release, refusal := m.admitShared(ctx, l, nodemesh.UDPKey(port), st)
	if refusal == "" && !m.holds(nodemesh.UDPKey(port)) {
		release()
		refusal = nodemesh.RefusalNotHolder
	}
	if refusal != "" {
		refuseStream(st, refusal)
		return
	}
	if m.cfg.ByWorkspace { // another customer's node: every client proves its address here
		open.Trusted = nil
	}
	m.acceptChannel(l, st, release, open.Datagrams, func(stream io.ReadWriteCloser, mux *udpflow.Mux, accept func() error) error {
		return m.cfg.UDPInjector.InjectUDP(stream, mux, udpflow.IDOf(open.Channel), port, open.Trusted, accept)
	})
}

func (m *Mesh) readOpen(st *yamux.Stream, open any) error {
	_ = st.SetReadDeadline(time.Now().Add(m.cfg.OpenTimeout))
	defer st.SetReadDeadline(time.Time{})
	return nodemesh.ReadMessage(st, open)
}

func refuseStream(st *yamux.Stream, reason string) {
	_ = st.SetWriteDeadline(time.Now().Add(writeDeadline))
	_ = nodemesh.WriteMessage(st, nodemesh.OpenAck{Refusal: reason})
	_ = st.Close()
}

// acceptChannel hands an admitted channel to inject, which calls accept once it takes it.
func (m *Mesh) acceptChannel(l *link, st *yamux.Stream, release func(), datagrams bool, inject func(stream io.ReadWriteCloser, mux *udpflow.Mux, accept func() error) error) {
	var mux *udpflow.Mux
	if datagrams {
		mux = m.companionOf(companionKey{Source{Node: l.peer.NodeID, Instance: l.instance}, true})
	}
	stream := &releasedStream{Stream: st, release: release}
	accepted := false
	err := inject(stream, mux, func() error {
		accepted = true
		_ = st.SetWriteDeadline(time.Now().Add(writeDeadline))
		defer st.SetWriteDeadline(time.Time{})
		return nodemesh.WriteMessage(st, nodemesh.OpenAck{OK: true})
	})
	if err != nil {
		if !accepted {
			refuseStream(st, refusalFor(err))
		}
		_ = stream.Close()
		return
	}
	m.accepted.Add(1)
}

// releasedStream gives the peer's stream slot back when the channel closes it.
type releasedStream struct {
	*yamux.Stream
	once    sync.Once
	release func()
}

func (s *releasedStream) Close() error {
	s.once.Do(s.release)
	return s.Stream.Close()
}

// companionOf is the live datagram connection with a peer process, nil without one.
func (m *Mesh) companionOf(key companionKey) *udpflow.Mux {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.companions[key]; c != nil && c.mux != nil && !c.mux.Ended() {
		return c.mux
	}
	return nil
}

// companionTo returns the datagram connection to l's process, dialling it when there is none; nil when UDP does not get
// through.
func (m *Mesh) companionTo(ctx context.Context, l *link) *udpflow.Mux {
	key := companionKey{Source{Node: l.peer.NodeID, Instance: l.instance}, false}
	lock := m.dialLock("udp\x00" + l.peer.NodeID)
	select {
	case lock <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	defer func() { <-lock }()
	if mux := m.companionOf(key); mux != nil {
		return mux
	}
	m.mu.Lock()
	last := m.companions[key]
	m.mu.Unlock()
	if last != nil && time.Since(last.failedAt) < companionRetry {
		return nil
	}
	conn, err := m.dialCompanion(ctx, l)
	m.report(StageDial, "datagrams to "+l.peer.NodeID, err)
	if err != nil {
		m.mu.Lock()
		if m.links[key.Source] == l { // linkDown forgets the failure with the link
			m.companions[key] = &companion{failedAt: time.Now()}
		}
		m.mu.Unlock()
		return nil
	}
	return m.keepCompanion(key, conn)
}

// keepCompanion records conn as key's companion while the process it belongs to is linked; linkDown ends it.
func (m *Mesh) keepCompanion(key companionKey, conn *quic.Conn) *udpflow.Mux {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil || m.ctx.Err() != nil || m.links[key.Source] == nil {
		_ = conn.CloseWithError(0, "not linked")
		return nil
	}
	if old := m.companions[key]; old != nil && old.close != nil {
		old.close()
	}
	c := &companion{mux: udpflow.NewMux(conn.Context(), conn), close: func() { _ = conn.CloseWithError(0, "") }}
	m.companions[key] = c
	return c.mux
}

// dropCompanions ends the datagram connections with a process whose link is gone. Caller holds m.mu.
func (m *Mesh) dropCompanions(src Source) {
	for _, inward := range []bool{false, true} {
		key := companionKey{src, inward}
		if c := m.companions[key]; c != nil && c.close != nil {
			c.close()
		}
		delete(m.companions, key)
	}
}

func (m *Mesh) dialCompanion(ctx context.Context, l *link) (*quic.Conn, error) {
	conf, err := nodemesh.ClientTLS(m.cfg.Certificate, nodemesh.EdgeDatagramALPN, l.peer)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	conn, err := quic.DialAddr(ctx, l.peer.Address(), conf, &quic.Config{EnableDatagrams: true, HandshakeIdleTimeout: m.cfg.DialTimeout, MaxIdleTimeout: companionIdle, KeepAlivePeriod: companionIdle / 3})
	if err != nil {
		return nil, err
	}
	err = func() error {
		st, err := conn.OpenStreamSync(ctx)
		if err != nil {
			return err
		}
		defer st.Close()
		_ = st.SetDeadline(time.Now().Add(m.cfg.DialTimeout))
		if err := nodemesh.WriteMessage(st, companionHello{Instance: m.instance, Target: l.instance}); err != nil {
			return err
		}
		var answer companionHello
		if err := nodemesh.ReadMessage(st, &answer); err != nil {
			return err
		}
		if support := conn.ConnectionState().SupportsDatagrams; answer.Instance != l.instance || !support.Local || !support.Remote {
			return errOtherProcess
		}
		return nil
	}()
	if err != nil {
		_ = conn.CloseWithError(0, "")
		return nil, err
	}
	return conn, nil
}

// DatagramTLS is what the node's QUIC listener answers a ClientHello of EdgeDatagramALPN with: only pinned peers pass.
func (m *Mesh) DatagramTLS() *tls.Config {
	return nodemesh.ServerTLS(m.cfg.Certificate, nodemesh.EdgeDatagramALPN, m.peerSet)
}

// AcceptDatagrams takes a connection the QUIC listener negotiated EdgeDatagramALPN on. It returns at once.
func (m *Mesh) AcceptDatagrams(conn *quic.Conn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx := m.ctx; ctx != nil && ctx.Err() == nil {
		m.wg.Go(func() {
			if err := m.acceptCompanion(ctx, conn); err != nil {
				_ = conn.CloseWithError(1, "refused")
			}
		})
		return
	}
	_ = conn.CloseWithError(1, "stopped")
}

func (m *Mesh) acceptCompanion(ctx context.Context, conn *quic.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	select {
	case <-conn.HandshakeComplete():
	case <-conn.Context().Done():
		return context.Cause(conn.Context())
	case <-ctx.Done():
		return ctx.Err()
	}
	peer, ok := nodemesh.PeerOf(conn.ConnectionState().TLS, m.peerSet())
	if !ok {
		return nodemesh.ErrPeerUnknown
	}
	st, err := conn.AcceptStream(ctx)
	if err != nil {
		return err
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(m.cfg.DialTimeout))
	var hello companionHello
	if err := nodemesh.ReadMessage(st, &hello); err != nil {
		return err
	}
	if hello.Target != m.instance {
		return errOtherProcess
	}
	// Kept before it is answered: the dialer may open a channel on it at once.
	if m.keepCompanion(companionKey{Source{Node: peer.NodeID, Instance: hello.Instance}, true}, conn) == nil {
		return errLinkGone
	}
	return nodemesh.WriteMessage(st, companionHello{Instance: m.instance})
}
