package forward

import (
	"context"
	"io"
	"net/netip"

	"github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// QUICInjector serves the HTTP/3 visitors a peer has for a name this node holds. Like UDPInjector it refuses with an error before it
// calls accept, and owns stream once it returns nil. visitor reports whether a packet's client address can be a visitor's.
type QUICInjector interface {
	InjectQUIC(stream io.ReadWriteCloser, mux *udpflow.Mux, open nodemesh.OpenQUIC, visitor func(netip.AddrPort) bool, accept func() error) error
}

// SetQUICInjector lets the node serve its peers' HTTP/3 visitors: its HTTP/3 server is made after the mesh.
func (m *Mesh) SetQUICInjector(injector QUICInjector) { m.quicInjector.Store(&injector) }

// QUICHolders lists, best first, the processes that serve host: the order TCP visitors are forwarded in.
func (m *Mesh) QUICHolders(host string) []Source {
	holders := m.dir.Holders(host)
	sources := make([]Source, len(holders))
	for i, h := range holders {
		sources[i] = Source{Node: h.NodeID, Instance: h.Instance}
	}
	return sources
}

// ForwardQUIC opens a channel to a node that holds host for the packets of its HTTP/3 visitors, whose connection IDs the holder makes
// with key and mark. handler takes the replies. ctx bounds only the opening.
func (m *Mesh) ForwardQUIC(ctx context.Context, host string, key, mark []byte, handler udpflow.Handler) (*udpflow.Channel, Source, error) {
	return m.forwardChannel(ctx, channelOpen{key: host, kind: streamQUIC, handler: handler, message: func(id string, datagrams bool) any {
		return nodemesh.OpenQUIC{V: 1, Name: host, From: m.cfg.NodeID, Hop: nodemesh.ForwardHop, Channel: id, Datagrams: datagrams, IDKey: key, Mark: mark}
	}})
}

// serveQUIC is the holder side of ForwardQUIC, with serveForward's checks of the peer and the name.
func (m *Mesh) serveQUIC(ctx context.Context, l *link, st *yamux.Stream) {
	var open nodemesh.OpenQUIC
	err := m.readOpen(st, &open)
	injector, names := m.quicInjector.Load(), m.cfg.Injector
	switch {
	case err != nil || open.Validate() != nil || open.From != l.peer.NodeID:
		refuseStream(st, nodemesh.RefusalBadRequest)
		return
	case !m.PeerCurrent(l.peer) || injector == nil:
		refuseStream(st, nodemesh.RefusalNotHolder)
		return
	}
	release, refusal := m.admitShared(ctx, l, open.Name, st)
	if refusal != "" {
		refuseStream(st, refusal)
		return
	}
	a, ok := names.(admitter)
	if err = errNotHeld; ok {
		err = m.admitHost(a, open.Name)
	}
	if err != nil {
		release()
		refuseStream(st, refusalFor(err))
		return
	}
	nodes := l.nodeAddresses()
	visitor := func(client netip.AddrPort) bool { return client.Port() != 0 && visitorAddress(client.Addr(), nodes) }
	m.acceptChannel(l, st, release, open.Datagrams, func(stream io.ReadWriteCloser, mux *udpflow.Mux, accept func() error) error {
		return (*injector).InjectQUIC(stream, mux, open, visitor, accept)
	})
}
