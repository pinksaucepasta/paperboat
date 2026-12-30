package runtime

import (
	"context"
	"crypto/tls"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
	"github.com/pinksaucepasta/paperboat/edge/internal/quicforward"
	"github.com/pinksaucepasta/paperboat/edge/internal/quicgate"
)

// visitorPendingHandshakes is how many unfinished QUIC handshakes one visitor address may hold (a per-client bound, not a node cap).
const visitorPendingHandshakes = 16

type HTTP3Server struct {
	Reporter *reporting.Reporter
	// Admit says whether this node answers the TLS server name itself. A handshake for a name it refuses fails at once; nil admits all.
	Admit func(host string) bool
	// Forward passes the visitors of names other edges serve to them; its Mesh is nil on a node that does not forward.
	Forward quicforward.Config
	// Datagrams takes the connections of peer edges that carry UDP packets; nil on a node that does not forward.
	Datagrams DatagramPeers
	address   string
	server    *http3.Server
	mu        sync.Mutex
	packet    net.PacketConn
	transport *quic.Transport
	done      chan error
	closed    bool
	forward   *quicforward.Conn // packet, when this node forwards
	// ended is closed once the HTTP/3 server is shut down; it ends the channels peers opened (InjectQUIC).
	ended chan struct{}
	// stopped is closed by Shutdown; it ends a wait for UDPReady.
	stopped chan struct{}
}

// DatagramPeers is the edge mesh's side of the datagram connections peers open on the HTTP/3 port (forward.Mesh).
type DatagramPeers interface {
	DatagramTLS() *tls.Config
	AcceptDatagrams(*quic.Conn)
}

func NewHTTP3Server(address string, handler http.Handler, tlsConfig *tls.Config, maxHeaderBytes int) (*HTTP3Server, error) {
	if _, _, err := net.SplitHostPort(address); err != nil || handler == nil || tlsConfig == nil || maxHeaderBytes < 1024 {
		return nil, ErrHTTPServerInvalid
	}
	server := &http3.Server{Addr: address, Handler: handler, TLSConfig: tlsConfig.Clone(), MaxHeaderBytes: maxHeaderBytes, IdleTimeout: 2 * time.Minute, QUICConfig: &quic.Config{Allow0RTT: false, HandshakeIdleTimeout: 10 * time.Second, MaxIdleTimeout: 2 * time.Minute, MaxIncomingStreams: 256, Versions: []quic.Version{quic.Version1, quic.Version2}}}
	return &HTTP3Server{address: address, server: server, stopped: make(chan struct{}), ended: make(chan struct{})}, nil
}

func (s *HTTP3Server) Start(ctx context.Context) error {
	if ctx == nil {
		return ErrHTTPServerInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.packet != nil {
		return ErrHTTPServerInvalid
	}
	packet, err := handover.ListenPacket("udp", s.address)
	if err != nil {
		return err
	}
	if s.Forward.Mesh != nil {
		socket, ok := packet.(quic.OOBCapablePacketConn)
		if ok {
			s.forward, err = quicforward.New(socket, s.Forward)
		}
		if err != nil || !ok {
			_ = packet.Close()
			return errors.Join(ErrHTTPServerInvalid, err)
		}
		packet = s.forward
	}
	s.server.Handler = httpDiagnosticHandler(ctx, "gateway_h3", s.Reporter, s.server.Handler)
	s.server.Logger = slog.New(slog.NewTextHandler(httpDiagnosticWriter{ctx: ctx, reporter: s.Reporter}, nil))
	// Visitors: a fresh address pays no Retry round trip; one with an unfinished handshake must prove itself, and no
	// address holds more than visitorPendingHandshakes unfinished (quicgate).
	s.server.ConnContext = func(ctx context.Context, c *quic.Conn) context.Context {
		go func() {
			select {
			case <-c.HandshakeComplete():
			case <-c.Context().Done():
			}
			quicgate.Settle(ctx)
		}()
		return ctx
	}
	transport := quicgate.NewTransport(packet, visitorPendingHandshakes, false)
	s.packet, s.transport, s.done = packet, transport, make(chan error, 1)
	stopped := s.stopped
	go func() {
		defer safego.Report()
		// An inheriting process reads UDP only after the process it replaces has exited.
		select {
		case <-handover.UDPReady():
		case <-stopped:
			s.done <- nil
			close(s.done)
			return
		}
		// ConfigureTLSConfig and an early listener are what http3.Server.Serve itself would set up.
		config, quicConfig := http3.ConfigureTLSConfig(s.admittedTLSConfig(s.Admit)), s.server.QUICConfig
		if s.Datagrams != nil {
			config, quicConfig = peerTLSConfig(config, s.Datagrams.DatagramTLS()), quicConfig.Clone()
			quicConfig.EnableDatagrams = true
		}
		listener, err := transport.ListenEarly(config, quicConfig)
		if err == nil {
			err = s.server.ServeListener(peerListener{listener, s.Datagrams})
		}
		if errors.Is(err, net.ErrClosed) {
			err = nil
		}
		s.done <- err
		close(s.done)
	}()
	return nil
}

// peerTLSConfig answers peer edges, who offer only their own protocol, before the visitors' name gate.
func peerTLSConfig(visitors, peers *tls.Config) *tls.Config {
	next := visitors.GetConfigForClient
	config := visitors.Clone()
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if slices.Equal(hello.SupportedProtos, peers.NextProtos) {
			return peers, nil
		}
		if next != nil {
			return next(hello)
		}
		return nil, nil
	}
	return config
}

// peerListener keeps peer edges' connections from the HTTP/3 server.
type peerListener struct {
	http3.QUICListener
	peers DatagramPeers
}

func (l peerListener) Accept(ctx context.Context) (*quic.Conn, error) {
	for {
		conn, err := l.QUICListener.Accept(ctx)
		if err != nil || conn.ConnectionState().TLS.NegotiatedProtocol != nodemesh.EdgeDatagramALPN {
			return conn, err
		}
		l.peers.AcceptDatagrams(conn)
	}
}

// errHTTP3NameNotServed refuses the handshake of a name this node does not serve.
var errHTTP3NameNotServed = errors.New("this node does not serve the name over HTTP/3")

// admittedTLSConfig is the server TLS config with the gate admit in front of its ClientHello selection.
func (s *HTTP3Server) admittedTLSConfig(admit func(host string) bool) *tls.Config {
	config := s.server.TLSConfig
	if admit == nil {
		return config
	}
	config = config.Clone()
	next := config.GetConfigForClient
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if !admit(strings.ToLower(strings.TrimSuffix(hello.ServerName, "."))) {
			return nil, errHTTP3NameNotServed
		}
		if next != nil {
			return next(hello)
		}
		return nil, nil
	}
	return config
}

func (s *HTTP3Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopped)
	server, packet, transport, forwarding, done := s.server, s.packet, s.transport, s.forward, s.done
	s.mu.Unlock()
	if packet == nil {
		return nil
	}
	err := server.Shutdown(ctx)
	if err != nil {
		_ = server.Close()
	}
	close(s.ended)
	if forwarding != nil {
		forwarding.Drain(ctx)
	}
	_ = packet.Close()
	if transport != nil {
		_ = transport.Close()
	}
	select {
	case serveErr := <-done:
		return errors.Join(err, serveErr)
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}

func (s *HTTP3Server) Done() <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done == nil {
		return closedErrorChannel(ErrHTTPServerInvalid)
	}
	return s.done
}
