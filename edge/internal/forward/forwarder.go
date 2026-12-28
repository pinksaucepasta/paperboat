package forward

import (
	"context"
	"net"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// Holders lists, best first, the peers that serve key. The listener forwards only when this is not empty.
func (m *Mesh) Holders(key string) []string {
	holders := m.dir.Holders(key)
	ids := make([]string, 0, len(holders))
	for _, h := range holders {
		if !slices.Contains(ids, h.NodeID) { // a node's processes are listed once, at the best one's place
			ids = append(ids, h.NodeID)
		}
	}
	return ids
}

// Forward passes the visitor on conn, which must replay the bytes already read from it (its ClientHello), to a node
// that serves key. ctx bounds only the opening: holders are tried in order (not draining, same region, id), then
// once more after a forced refresh of the server's holder snapshot. The returned error is a *Failure when no holder
// took the visitor; no byte has then reached the visitor, so the caller may still answer it. Once a holder took the
// visitor Forward copies until either side ends, whatever ctx does (a drain must not cut forwarded visitors; only
// Stop does), and returns nil. The caller closes conn.
func (m *Mesh) Forward(ctx context.Context, conn net.Conn, key string) error {
	m.mu.Lock()
	life := m.ctx
	m.mu.Unlock()
	if life == nil {
		return &Failure{Stage: StageLookup, Err: ErrStopped}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*(m.cfg.DialTimeout+m.cfg.OpenTimeout))
	defer cancel()
	// The visitor address is the accepted socket's own, never a forwarding header: the holder takes it as the client
	// address of the owner's IP rules (see serveForward).
	visitor := conn.RemoteAddr().String()
	hello, ok := helloFor(conn, key)
	if !ok {
		m.holderMiss.Add(1)
		m.outcome(OutcomeHolderMiss)
		return &Failure{Stage: StageLookup, Err: ErrNoHolder}
	}
	tried := map[Source]bool{}
	var last *Failure
	for round := range 2 {
		if round == 1 {
			m.again(ctx)
		}
		for _, h := range m.dir.Holders(key) {
			src := Source{Node: h.NodeID, Instance: h.Instance}
			if tried[src] || ctx.Err() != nil {
				continue
			}
			tried[src] = true
			stream, used, sent, failure := m.openStream(ctx, h, key, visitor, hello)
			if failure != nil && !sent && m.replacedLink(src, used) {
				// The stream never opened on a losing duplicate closed under it: once more on the kept link. Nothing
				// reached the holder, so the visitor cannot arrive twice.
				stream, used, _, failure = m.openStream(ctx, h, key, visitor, hello)
			}
			if failure != nil {
				last = failure
				continue
			}
			if stream == nil {
				last = &Failure{Stage: StageOpen, Err: ErrUnavailable}
				continue
			}
			m.forwarded.Add(1)
			m.outcome(OutcomeForwarded)
			pipe(life, conn, stream, &m.bytesOut, &m.bytesIn)
			_ = stream.Close() // gives back its place in the link's outbound
			return nil
		}
	}
	if last == nil {
		m.holderMiss.Add(1)
		m.outcome(OutcomeHolderMiss)
		return &Failure{Stage: StageLookup, Err: ErrNoHolder}
	}
	return last
}

// openStream opens a forward stream to node id and waits for its ack. It returns the stream when the holder took
// the visitor, a nil stream and nil failure when the holder refused (the refusal is counted), and a failure when
// the node could not be reached or did not answer. sent is false when no stream opened, so nothing reached the
// holder. A stream counts in its link's outbound from the moment it opens, so a draining duplicate is not closed under it.
func (m *Mesh) openStream(ctx context.Context, h Holder, key, visitor string, hello []byte) (_ *streamConn, _ *link, sent bool, _ *Failure) {
	l, err := m.linkTo(ctx, h)
	if err != nil {
		m.unreachable.Add(1)
		m.outcome(OutcomeUnreachable)
		return nil, nil, false, &Failure{Stage: StageDial, Err: err}
	}
	octx, cancel := context.WithTimeout(ctx, m.cfg.OpenTimeout)
	defer cancel()
	st, err := l.sess.OpenStream(octx)
	if err != nil {
		m.unreachable.Add(1)
		m.outcome(OutcomeUnreachable)
		return nil, l, false, &Failure{Stage: StageOpen, Err: err}
	}
	unshare, ok := m.share(h.NodeID, key, func() { _ = st.Reset() })
	if !ok {
		_ = st.Reset()
		return nil, l, false, &Failure{Stage: StageLookup, Err: ErrNoHolder}
	}
	l.outbound.Add(1)
	left := func() { unshare(); l.outbound.Add(-1) }
	deadline := time.Now().Add(m.cfg.OpenTimeout)
	_ = st.SetDeadline(deadline)
	var ack nodemesh.OpenAck
	err = writeStreamKind(st, streamForward)
	if err == nil {
		err = nodemesh.WriteMessage(st, nodemesh.Open{V: 1, Name: key, Visitor: visitor, From: m.cfg.NodeID, Hop: nodemesh.ForwardHop, Hello: hello})
	}
	if err == nil {
		err = nodemesh.ReadMessage(st, &ack)
	}
	if err != nil {
		_ = st.Reset()
		left()
		m.unreachable.Add(1)
		m.outcome(OutcomeUnreachable)
		return nil, l, true, &Failure{Stage: StageOpen, Err: err}
	}
	_ = st.SetDeadline(time.Time{})
	if ack.OK {
		return newStreamConn(st, nil, l.remote, nil, left), l, true, nil
	}
	_ = st.Close()
	left()
	switch ack.Refusal {
	case nodemesh.RefusalNotHolder:
		m.holderMiss.Add(1)
		m.outcome(OutcomeHolderMiss)
		m.dir.Refused(key, h)
	case nodemesh.RefusalLoop:
		m.loopRefused.Add(1)
		m.outcome(OutcomeLoopRefused)
	default: // draining, busy, not_ready, bad_request: the holder is kept for later visitors
		m.outcome(OutcomeRefused)
	}
	return nil, l, true, nil
}

// replacedLink reports whether used is no longer src's current link and a live one replaced it (a losing duplicate).
func (m *Mesh) replacedLink(src Source, used *link) bool {
	if used == nil {
		return false
	}
	var cur *link
	if src.Instance == "" { // a holder only the server seed lists: its node's live link
		cur = m.liveLink(src.Node)
	} else {
		m.mu.Lock()
		cur = m.links[src]
		m.mu.Unlock()
	}
	return cur != nil && cur != used && !cur.sess.IsClosed()
}

// helloConn is a visitor connection that remembers the ClientHello bytes it replays.
type helloConn interface{ ClientHello() []byte }

// helloFor is the ClientHello the holder needs before it acks an HTTPS key (none for a raw TCP key). It reports false
// when the hostname's visitor has no hello or one over nodemesh.MaxHello: such a visitor is not forwarded.
func helloFor(conn net.Conn, key string) ([]byte, bool) {
	if _, tcp := nodemesh.ParseTCPKey(key); tcp {
		return nil, true
	}
	h, ok := conn.(helloConn)
	if !ok {
		return nil, false
	}
	hello := h.ClientHello()
	return hello, len(hello) > 0 && len(hello) <= nodemesh.MaxHello
}

// linkTo returns the link to the process that announced h; for a holder only the server seed lists, a live link to
// its node, dialling one when none is up.
func (m *Mesh) linkTo(ctx context.Context, h Holder) (*link, error) {
	if h.Instance != "" {
		m.mu.Lock()
		l := m.links[Source{Node: h.NodeID, Instance: h.Instance}]
		m.mu.Unlock()
		if l == nil || l.sess.IsClosed() {
			return nil, errLinkGone
		}
		return l, nil
	}
	peer, ok := m.peerSet().Lookup(h.NodeID)
	if !ok {
		return nil, errUnknownPeer
	}
	return m.connect(ctx, peer)
}

// TCPPorts lists the public raw TCP ports some peer holds a tunnel for: the ports this node listens on too, to
// forward the visitors who dial them here.
func (m *Mesh) TCPPorts() []nodemesh.EntryPort { return m.dir.TCPPorts() }
