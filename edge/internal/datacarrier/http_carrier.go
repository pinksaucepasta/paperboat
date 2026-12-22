package datacarrier

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
)

var ErrCarrierHTTPPanic = errors.New("data carrier HTTP handler panicked")
var errCarrierListener = errors.New("data carrier listener failed")

// HTTPService serves authenticated, full-duplex CONNECT carriers over real
// HTTP/2 and HTTP/3 listeners.
type HTTPService struct {
	ctx            context.Context
	cancel         context.CancelFunc
	config         Config
	tcp            net.Listener
	tcpHandshake   *handshakeListener // the TCP carrier's TLS gate; tunnel conns enter through it too
	udp            net.PacketConn
	quic           *quic.Transport
	h2             *http.Server
	h3             *http3.Server
	accepted       chan *Server
	done           chan struct{}
	rebindInterval time.Duration
	once           sync.Once
	failure        error
	onFailure      func(context.Context, error)
	observationCtx atomic.Pointer[context.Context]
	serversMu      sync.Mutex
	servers        map[*Server]struct{}
}

func NewHTTPService(ctx context.Context, config ServiceConfig) (*HTTPService, error) {
	if ctx == nil || (config.TCP == nil && config.QUIC == nil) {
		return nil, ErrInvalidEndpoint
	}
	carrier := config.Carrier.withDefaults()
	if err := carrier.validateListener(); err != nil {
		return nil, err
	}
	rebind := config.RebindInterval
	if rebind == 0 {
		rebind = DefaultRebindInterval
	}
	if rebind < 0 {
		return nil, ErrInvalidEndpoint
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	s := &HTTPService{ctx: serviceCtx, cancel: cancel, config: carrier, onFailure: config.OnFailure, rebindInterval: rebind, accepted: make(chan *Server, carrier.QueueDepth), done: make(chan struct{}), servers: make(map[*Server]struct{})}
	if config.TCP != nil {
		if err := config.TCP.validateServer(); err != nil {
			cancel()
			return nil, err
		}
		tlsConfig, err := serverTLSConfig(config.TCP.TLS)
		if err != nil {
			cancel()
			return nil, err
		}
		tlsConfig.NextProtos = []string{"h2"}
		listener, err := handover.Listen("tcp", config.TCP.Address)
		if err != nil {
			cancel()
			return nil, err
		}
		s.tcp = listener
		handler := s.handler(*config.TCP, "h2")
		s.h2 = &http.Server{Handler: s.accessHandler("carrier_h2", handler), ErrorLog: log.New(carrierHTTPDiagnosticWriter{s}, "", 0), TLSConfig: tlsConfig, ReadHeaderTimeout: carrier.StreamOpenLimit, MaxHeaderBytes: 16 << 10, ConnContext: func(ctx context.Context, connection net.Conn) context.Context {
			return context.WithValue(ctx, httpTLSConnectionKey{}, connection)
		}}
		s.h2.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: carrier.MaximumStreams}
		s.tcpHandshake = newHandshakeListener(listener, tlsConfig, carrier.StreamOpenLimit, s.observeFailure)
		go func() {
			defer safego.Report()
			if err := s.h2.Serve(s.tcpHandshake); err != nil && !errors.Is(err, http.ErrServerClosed) && serviceCtx.Err() == nil {
				s.shutdown(carrierFailure{sentinel: errCarrierListener, cause: err})
			}
		}()
	}
	if config.QUIC != nil {
		if err := config.QUIC.validateServer(); err != nil {
			_ = s.Close()
			return nil, err
		}
		tlsConfig, err := serverTLSConfig(config.QUIC.TLS)
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		tlsConfig.NextProtos = []string{"h3"}
		packet, err := handover.ListenPacket("udp", config.QUIC.Address)
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		s.udp = packet
		quicConfig := endpointQUICConfig(carrier)
		quicConfig.MaxIncomingUniStreams = 3
		s.h3 = &http3.Server{Handler: s.accessHandler("carrier_h3", s.handler(*config.QUIC, "h3")), Logger: slog.New(slog.NewTextHandler(carrierHTTPDiagnosticWriter{s}, nil)), TLSConfig: tlsConfig, QUICConfig: quicConfig, MaxHeaderBytes: 16 << 10,
			ConnContext: func(ctx context.Context, c *quic.Conn) context.Context {
				ctx = context.WithValue(ctx, httpQUICConnectionKey{}, c)
				go func() {
					select {
					case <-c.HandshakeComplete():
					case <-c.Context().Done():
					}
					settleQUICHandshake(ctx)
				}()
				return ctx
			}}
		s.quic = newQUICTransport(packet)
		go func() {
			defer safego.Report()
			// An inheriting process reads UDP only after the process it replaces has exited.
			select {
			case <-handover.UDPReady():
			case <-serviceCtx.Done():
				return
			}
			// ConfigureTLSConfig and an early listener are what http3.Server.Serve itself would set up.
			listener, err := s.quic.ListenEarly(http3.ConfigureTLSConfig(tlsConfig), quicConfig)
			if err == nil {
				err = s.h3.ServeListener(listener)
			}
			if err != nil && !errors.Is(err, http.ErrServerClosed) && serviceCtx.Err() == nil {
				s.shutdown(carrierFailure{sentinel: errCarrierListener, cause: err})
			}
		}()
	}
	go func() {
		select {
		case <-serviceCtx.Done():
			_ = s.Close()
		case <-s.done:
		}
	}()
	return s, nil
}

func (s *HTTPService) handler(endpoint EndpointConfig, alpn string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "invalid carrier method", http.StatusMethodNotAllowed)
			return
		}
		state := r.TLS
		if state == nil {
			if connection, ok := r.Context().Value(httpTLSConnectionKey{}).(*tls.Conn); ok {
				connectionState := connection.ConnectionState()
				state = &connectionState
			}
		}
		if state == nil || state.NegotiatedProtocol != alpn {
			http.Error(w, "invalid carrier protocol", http.StatusUpgradeRequired)
			return
		}
		identity, err := bindEndpointPeer(endpoint, *state)
		if err != nil {
			http.Error(w, "carrier authentication failed", http.StatusForbidden)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			s.observeFailure(reporting.InternalFailure{Stage: "carrier_duplex", Err: errors.New("the carrier response writer cannot flush")})
			http.Error(w, "duplex unavailable", http.StatusInternalServerError)
			return
		}
		var connectionContext context.Context
		connection, ok := r.Context().Value(httpQUICConnectionKey{}).(*quic.Conn)
		if ok {
			connectionContext = connection.Context()
		}
		link := &httpServerLink{body: r.Body, writer: w, flush: flusher, ctx: r.Context(), done: make(chan struct{}), serviceDone: s.done, end: quicend.NewLink(connectionContext, http3PeerError)}
		carrierConfig := s.config
		carrierConfig.Identity = identity
		// Session keepalives may write immediately; serialize the initial HTTP
		// headers with all later carrier writes through the existing link owner.
		link.writeMu.Lock()
		server, err := NewServer(s.ctx, link, carrierConfig)
		if err != nil {
			link.writeMu.Unlock()
			_ = link.Close()
			return
		}
		server.carryDatagrams(connection)
		s.serversMu.Lock()
		select {
		case <-s.done:
			s.serversMu.Unlock()
			link.writeMu.Unlock()
			_ = server.Close()
			return
		default:
		}
		s.servers[server] = struct{}{}
		s.serversMu.Unlock()
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		link.writeMu.Unlock()
		select {
		case s.accepted <- server:
		case <-s.done:
			_ = server.Close()
		}
		// A carrier whose machine key no admission names any more (the machine was removed or revoked) is closed
		// now. Left open it sat idle until the next edge handover cut it, and its redial was refused there
		// (gated edge deploy 2026-11-12 22:06Z: 34 unknown_machine refusals). A miss that leaves the key known
		// (a newer session, an expired admission during a control outage) keeps the carrier.
		recheck := time.NewTicker(s.rebindInterval)
		defer recheck.Stop()
	serving:
		for {
			select {
			case <-server.Done():
				break serving
			case <-r.Context().Done():
				_ = server.Close()
				break serving
			case <-s.done:
				_ = server.Close()
				break serving
			case <-recheck.C:
				var refusal CarrierRefusal
				if _, err := bindEndpointPeer(endpoint, *state); errors.As(err, &refusal) && refusal == RefusalUnknownMachine {
					_ = server.Close()
					break serving
				}
			}
		}
		_ = link.Close()
		s.serversMu.Lock()
		delete(s.servers, server)
		s.serversMu.Unlock()
	})
}

type httpTLSConnectionKey struct{}

type httpQUICConnectionKey struct{}

// http3PeerError says who ended an HTTP/3 stream or connection that failed with err.
func http3PeerError(err error) (remote, ok bool) {
	var failure *http3.Error
	if !errors.As(err, &failure) {
		return false, false
	}
	return failure.Remote, true
}

func (s *HTTPService) Accept(ctx context.Context) (*Server, error) {
	if s == nil || ctx == nil {
		return nil, ErrInvalidEndpoint
	}
	// The single assembly consumer supplies the borrowed invocation context.
	s.observationCtx.CompareAndSwap(nil, &ctx)
	select {
	case server := <-s.accepted:
		return server, nil
	case <-s.done:
		if s.failure != nil {
			return nil, s.failure
		}
		return nil, ErrCarrierClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (s *HTTPService) TCPAddr() net.Addr {
	if s == nil || s.tcp == nil {
		return nil
	}
	return s.tcp.Addr()
}
func (s *HTTPService) QUICAddr() net.Addr {
	if s == nil || s.udp == nil {
		return nil
	}
	return s.udp.LocalAddr()
}

// ErrCarrierTunnelRefused is a tunnelled carrier connection the TCP carrier did not take: this service has no TCP
// carrier, it is closed, or the connection's address already has its cap of unfinished handshakes.
var ErrCarrierTunnelRefused = errors.New("data carrier tunnel connection refused")

// ServeTunnel runs a connection that reached the edge through its HTTPS carrier tunnel (shared/carriertunnel) down
// the TCP carrier's own path: the same TLS 1.3 mTLS config and machine-identity check, handshake deadline and
// per-address cap, and the same HTTP/2 server. conn.RemoteAddr() must be the outer socket's peer. It returns at
// once; the carrier owns conn from here and closes it on every path, including a refusal.
func (s *HTTPService) ServeTunnel(conn net.Conn) error {
	if s == nil || s.tcpHandshake == nil {
		_ = conn.Close()
		return ErrCarrierTunnelRefused
	}
	select {
	case <-s.done:
		_ = conn.Close()
		return ErrCarrierTunnelRefused
	default:
	}
	if !s.tcpHandshake.admit(conn) {
		return ErrCarrierTunnelRefused
	}
	return nil
}

func (s *HTTPService) Close() error {
	if s == nil {
		return nil
	}
	s.shutdown(nil)
	return nil
}

func (s *HTTPService) shutdown(failure error) {
	s.once.Do(func() {
		s.failure = failure
		close(s.done)
		s.cancel()
		if s.h2 != nil {
			_ = s.h2.Close()
		}
		if s.h3 != nil {
			_ = s.h3.Close()
		}
		if s.tcp != nil {
			_ = s.tcp.Close()
		}
		if s.quic != nil {
			_ = s.quic.Close()
		}
		if s.udp != nil {
			_ = s.udp.Close()
		}
		s.serversMu.Lock()
		for server := range s.servers {
			_ = server.Close()
		}
		s.serversMu.Unlock()
	})
}

func (s *HTTPService) observeFailure(err error) {
	if s.onFailure == nil {
		return
	}
	ctx := s.ctx
	if borrowed := s.observationCtx.Load(); borrowed != nil {
		ctx = *borrowed
	}
	s.onFailure(ctx, err)
}

// accessHandler is a carrier listener's handler: panic safety inside the shared end line and 5xx report.
func (s *HTTPService) accessHandler(server string, next http.Handler) http.Handler {
	return httpaccess.Wrap(httpaccess.Options{Server: server, Report: func(_ context.Context, failure httpaccess.Failure) {
		s.observeFailure(failure)
	}}, s.safeHandler(next))
}

func (s *HTTPService) safeHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer func() {
			if value := recover(); value != nil {
				if value != http.ErrAbortHandler {
					httpaccess.MarkReported(request.Context())
					s.observeFailure(ErrCarrierHTTPPanic)
				}
				panic(http.ErrAbortHandler)
			}
		}()
		next.ServeHTTP(writer, request)
	})
}

// Already formatted SDK/stdlib messages may contain private peer or panic data.
// Their bytes are discarded, rather than inspected or sanitized heuristically.
type carrierHTTPDiagnosticWriter struct{ service *HTTPService }

func (writer carrierHTTPDiagnosticWriter) Write(data []byte) (int, error) {
	text := strings.TrimSpace(string(data))
	if len(text) > 240 {
		text = text[:240]
	}
	slog.Warn("carrier_http_diagnostic", "text", text)
	failure := ErrCarrierHTTPServer
	if ClientCausedDiagnostic(data) {
		failure = errCarrierConnection
	}
	writer.service.observeFailure(failure)
	return len(data), nil
}

type httpServerLink struct {
	body    io.ReadCloser
	writer  http.ResponseWriter
	flush   http.Flusher
	ctx     context.Context
	done    chan struct{}
	once    sync.Once
	writeMu sync.Mutex
	closed  bool
	// end keeps why the connection or request ended; serviceDone says this edge is closing them itself.
	end         *quicend.Link
	serviceDone <-chan struct{}
}

func (l *httpServerLink) endCause() string { return l.end.Cause() }

func (l *httpServerLink) Read(p []byte) (int, error) {
	n, err := l.body.Read(p)
	l.end.Observe(err)
	return n, err
}
func (l *httpServerLink) Write(p []byte) (int, error) {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	if l.closed {
		return 0, io.ErrClosedPipe
	}
	select {
	case <-l.ctx.Done():
		return 0, l.ctx.Err()
	default:
	}
	n, err := l.writer.Write(p)
	l.end.Observe(err)
	if err == nil {
		l.flush.Flush()
	}
	return n, err
}
func (l *httpServerLink) Close() error {
	var err error
	l.once.Do(func() {
		// Before anything is torn down, and outside writeMu: a stalled write holds it.
		requestEnded := l.ctx != nil && l.ctx.Err() != nil
		select {
		case <-l.serviceDone:
			requestEnded = false
		default:
		}
		l.end.Seal(requestEnded)
		// A write stalled on flow control holds writeMu: fail it so Close (and yamux's teardown, which waits for its
		// send loop) cannot hang. Still before the handler returns, as the ResponseWriter requires.
		if !l.writeMu.TryLock() {
			_ = http.NewResponseController(l.writer).SetWriteDeadline(time.Now())
			l.writeMu.Lock()
		}
		defer l.writeMu.Unlock()
		l.closed = true
		close(l.done)
		err = l.body.Close()
	})
	return err
}
