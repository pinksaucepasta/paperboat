package runtime

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/edge/internal/quicforward"
	"github.com/pinksaucepasta/paperboat/edge/internal/quicgate"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go/http3"
)

// channelBacklog is how many packets of a channel wait for its QUIC server; more are dropped, as a full socket drops them.
const channelBacklog = 256

// InjectQUIC serves the HTTP/3 visitors a peer edge has for open.Name, and for no other name (forward.QUICInjector). They reach the same
// server as this node's own visitors.
func (s *HTTP3Server) InjectQUIC(stream io.ReadWriteCloser, mux *udpflow.Mux, open nodemesh.OpenQUIC, visitor func(netip.AddrPort) bool, accept func() error) error {
	s.mu.Lock()
	serving := s.packet != nil && !s.closed
	s.mu.Unlock()
	if !serving {
		return forward.ErrDraining
	}
	admit := func(host string) bool { return host == open.Name && (s.Admit == nil || s.Admit(host)) }
	if !admit(open.Name) {
		return errHTTP3NameNotServed
	}
	ids, err := quicforward.NewIDs(open.IDKey, open.Mark)
	if err != nil {
		return err
	}
	if err := accept(); err != nil {
		return err
	}
	conn := &channelConn{arrived: make(chan visitorPacket, channelBacklog), visitor: visitor}
	if conn.channel, err = udpflow.Accept(stream, mux, udpflow.IDOf(open.Channel), conn.deliver, nil); err != nil {
		return err
	}
	transport := quicgate.NewTransport(conn, visitorPendingHandshakes, false)
	transport.ConnectionIDGenerator = ids
	listener, err := transport.ListenEarly(http3.ConfigureTLSConfig(s.admittedTLSConfig(admit)), s.server.QUICConfig)
	if err != nil {
		_ = conn.Close()
		return err
	}
	go func() {
		defer safego.Report()
		_ = s.server.ServeListener(listener) // ends with the listener or the server
	}()
	go func() {
		defer safego.Report()
		select {
		case <-conn.channel.Done():
		case <-s.ended:
		}
		_ = conn.Close()
		_ = transport.Close()
	}()
	return nil
}

type visitorPacket struct {
	client net.Addr
	data   []byte
}

// channelConn is the UDP socket of the visitors on one channel.
type channelConn struct {
	channel *udpflow.Channel
	arrived chan visitorPacket
	visitor func(netip.AddrPort) bool
}

var _ net.PacketConn = (*channelConn)(nil)

func (c *channelConn) deliver(client netip.AddrPort, data []byte) {
	client = udpflow.Client(client)
	if !c.visitor(client) {
		return
	}
	select {
	case c.arrived <- visitorPacket{net.UDPAddrFromAddrPort(client), bytes.Clone(data)}:
	default:
	}
}

func (c *channelConn) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case p := <-c.arrived:
		return copy(b, p.data), p.client, nil
	case <-c.channel.Done():
		return 0, nil, net.ErrClosed
	}
}

func (c *channelConn) WriteTo(b []byte, client net.Addr) (int, error) {
	addr, ok := client.(*net.UDPAddr)
	if !ok {
		return 0, net.InvalidAddrError("not a UDP address")
	}
	to := addr.AddrPort()
	c.channel.Send(netip.AddrPortFrom(to.Addr().Unmap(), to.Port()), b)
	return len(b), nil
}

func (c *channelConn) Close() error { return c.channel.Close() }

// LocalAddr marks the client addresses as told by a verified peer, as for a forwarded TCP visitor (forward.attestedAddr).
func (c *channelConn) LocalAddr() net.Addr { return attestedVisitorAddr{} }

// The deadlines are only used to end a read, which Close does; there are no socket buffers.
func (*channelConn) SetDeadline(time.Time) error      { return nil }
func (*channelConn) SetReadDeadline(time.Time) error  { return nil }
func (*channelConn) SetWriteDeadline(time.Time) error { return nil }
func (*channelConn) SetReadBuffer(int) error          { return nil }
func (*channelConn) SetWriteBuffer(int) error         { return nil }

type attestedVisitorAddr struct{}

func (attestedVisitorAddr) Network() string  { return "udp" }
func (attestedVisitorAddr) String() string   { return "forwarded" }
func (attestedVisitorAddr) AttestedVisitor() {}
