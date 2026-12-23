package connector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/dnscap"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/quicdial"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

var ErrHTTP3Unavailable = errors.New("HTTP/3 connector establishment timed out")

const httpCarrierPath = connectorprotocol.CarrierHTTPPath

// HTTPCarrierFailure retains the finite HTTP establishment boundary without
// exposing a peer response body or transport error text.
type HTTPCarrierFailure struct {
	Stage  string
	Status int
	Cause  error
}

func (e *HTTPCarrierFailure) Error() string         { return "HTTP carrier establishment failed" }
func (e *HTTPCarrierFailure) Unwrap() error         { return e.Cause }
func (e *HTTPCarrierFailure) DiagnosticStatus() int { return e.Status }

// NewHTTPNetworkDialer carries the existing bounded yamux carrier through a
// full-duplex HTTP CONNECT over explicit HTTP3 and HTTP2 transports.
func NewHTTPNetworkDialer(config NetworkDialerConfig) DataCarrierDialer {
	var tunnelFirstUntil atomic.Int64 // unix ns: until then HTTP/2 goes through the tunnel first
	return func(ctx context.Context, request DataCarrierDialRequest) (DataCarrierDialResult, error) {
		var endpoint DataCarrierEndpointConfig
		var h3 bool
		switch request.Transport {
		case HTTP3:
			endpoint, h3 = config.QUIC, true
		case HTTP2:
			endpoint = config.TCPMux
		default:
			return DataCarrierDialResult{}, newTransportDialError(request.Transport, ErrInvalidDataCarrierEndpoint)
		}
		attemptCtx := ctx
		cancelAttempt := func() {}
		if h3 {
			attemptCtx, cancelAttempt = context.WithTimeout(ctx, 2*time.Second)
		}
		var link io.ReadWriteCloser
		var identity DataCarrierIdentity
		var err error
		if h3 {
			link, identity, err = dialHTTPCarrier(attemptCtx, endpoint, true, nil)
		} else {
			link, identity, err = dialHTTP2(attemptCtx, endpoint, config.Tunnel, &tunnelFirstUntil)
		}
		cancelAttempt()
		if h3 && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return DataCarrierDialResult{}, &TransportDialError{Transport: request.Transport, Err: ErrHTTP3Unavailable, Fallback: true}
		}
		if h3 && http3FailureFallsBack(ctx, err) {
			return DataCarrierDialResult{}, &TransportDialError{Transport: request.Transport, Err: err, Fallback: true}
		}
		if err != nil {
			return DataCarrierDialResult{}, newTransportDialError(request.Transport, err)
		}
		if request.Identity != (DataCarrierIdentity{}) && identity != request.Identity {
			closeErr := link.Close()
			return DataCarrierDialResult{}, newTransportDialError(request.Transport, &dataCarrierPeerAuthorityFailure{cause: errors.Join(ErrDataCarrierAdmission, closeErr)})
		}
		return DataCarrierDialResult{Link: link, PeerIdentity: identity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
	}
}

// http3FailureFallsBack reports whether a failed HTTP/3 dial may be retried over
// HTTP/2. A network that blocks UDP fails QUIC at once (EPERM from a local
// firewall's drop, ENETUNREACH, EHOSTUNREACH) as often as it times out, so every
// failure falls back except the caller's own cancellation and a refusal of this
// endpoint or identity, which HTTP/2 would meet too.
func http3FailureFallsBack(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, ErrInvalidDataCarrierEndpoint) && !errors.Is(err, ErrDataCarrierAdmission)
}

// tunnelDirectTimeout bounds the direct HTTP/2 attempt when the edge offers its HTTPS tunnel, so a firewall that
// drops the carrier port leaves the tunnel time within the pool's attempt, as HTTP/3 gets 2 s before HTTP/2.
const tunnelDirectTimeout = 2 * time.Second

// errHTTP2DirectUnavailable is a direct HTTP/2 attempt that ran out of tunnelDirectTimeout.
var errHTTP2DirectUnavailable = errors.New("direct HTTP/2 connector establishment timed out")

// dialHTTP2 dials the HTTP/2 carrier directly and, when tunnel.URL is set and the direct dial failed on the network
// or TLS handshake, through the edge's HTTPS tunnel: the same pinned mTLS config, CONNECT and yamux run over the
// tunnel's byte stream, so the tunnel carries no trust. A tunnel that worked (or a direct path that just failed) is
// tried first for preferFallbackFor, like the pool's HTTP/3 to HTTP/2 memory; a tunnel failure clears that.
func dialHTTP2(ctx context.Context, endpoint DataCarrierEndpointConfig, tunnel carriertunnel.DialConfig, tunnelFirstUntil *atomic.Int64) (io.ReadWriteCloser, DataCarrierIdentity, error) {
	if tunnel.URL == "" {
		return dialHTTPCarrier(ctx, endpoint, false, nil)
	}
	viaTunnel := func(ctx context.Context, _, _ string) (net.Conn, error) { return carriertunnel.Dial(ctx, tunnel) }
	if time.Now().UnixNano() < tunnelFirstUntil.Load() {
		link, identity, err := dialHTTPCarrier(ctx, endpoint, false, viaTunnel)
		if err != nil {
			tunnelFirstUntil.Store(0)
		}
		return link, identity, err
	}
	directCtx, cancel := context.WithTimeout(ctx, tunnelDirectTimeout)
	link, identity, err := dialHTTPCarrier(directCtx, endpoint, false, nil)
	cancel()
	if err == nil || ctx.Err() != nil {
		return link, identity, err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = errHTTP2DirectUnavailable
	} else if failure := (*HTTPCarrierFailure)(nil); !errors.As(err, &failure) || failure.Stage != "round_trip" {
		return nil, DataCarrierIdentity{}, err // the edge answered: the tunnel reaches the same edge
	}
	noteTLSInspection(err, endpoint.TLS.ServerName, endpoint.Address, nil)
	// Set before the tunnel attempt on purpose: if 2 s of direct left it too little time, the retry goes straight to the tunnel with the full 5 s.
	tunnelFirstUntil.Store(time.Now().Add(preferFallbackFor).UnixNano())
	link, identity, tunnelErr := dialHTTPCarrier(ctx, endpoint, false, viaTunnel)
	if tunnelErr != nil {
		return nil, DataCarrierIdentity{}, errors.Join(tunnelErr, err)
	}
	return link, identity, nil
}

// tlsInspectionLast is the unix ns of the last "TLS inspection detected" line: one per preferFallbackFor per process.
var tlsInspectionLast atomic.Int64

// noteTLSInspection logs when the direct pinned handshake failed on a certificate that verifies under roots (nil:
// the system roots): a company firewall re-signing TLS. It changes nothing about trust; the tunnel keeps the pin.
func noteTLSInspection(err error, serverName, address string, roots *x509.CertPool) bool {
	var verification *tls.CertificateVerificationError
	if !errors.As(err, &verification) || len(verification.UnverifiedCertificates) == 0 {
		return false
	}
	if serverName == "" {
		serverName, _, _ = net.SplitHostPort(address)
	}
	intermediates := x509.NewCertPool()
	for _, certificate := range verification.UnverifiedCertificates[1:] {
		intermediates.AddCert(certificate)
	}
	if _, verifyErr := verification.UnverifiedCertificates[0].Verify(x509.VerifyOptions{DNSName: serverName, Roots: roots, Intermediates: intermediates}); verifyErr != nil {
		return false
	}
	now, last := time.Now().UnixNano(), tlsInspectionLast.Load()
	if now-last >= int64(preferFallbackFor) && tlsInspectionLast.CompareAndSwap(last, now) {
		diagnosticlog.TryWarn("TLS inspection detected; using the HTTPS tunnel", "edge", serverName)
	}
	return true
}

// http3PeerError says who ended an HTTP/3 stream or connection that failed with err.
func http3PeerError(err error) (remote, ok bool) {
	var failure *http3.Error
	if !errors.As(err, &failure) {
		return false, false
	}
	return failure.Remote, true
}

// withDialDeadline gives a dial the attempt's deadline. The request context outlives the attempt (WithoutCancel)
// and so carries no deadline, which the kept-address dials read to leave a lookup half of what is left.
func withDialDeadline(dialCtx, attempt context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := attempt.Deadline(); ok {
		return context.WithDeadline(dialCtx, deadline)
	}
	return dialCtx, func() {}
}

// dialVerified dials verified with address's port when there is one, and address when that fails or takes too long: this network may
// reach the edge only by its name (IPv6 only, or an address on its own LAN).
func dialVerified[C any](ctx context.Context, verified netip.Addr, address string, dial func(context.Context, string) (C, error)) (C, error) {
	if _, port, err := net.SplitHostPort(address); err == nil && verified.IsValid() {
		wait := dnscap.KeptDialWait
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline)/2)
		}
		bounded, cancel := context.WithTimeout(ctx, wait)
		connection, err := dial(bounded, net.JoinHostPort(verified.String(), port))
		cancel()
		if err == nil || ctx.Err() != nil {
			return connection, err
		}
	}
	return dial(ctx, address)
}

// dialHTTPCarrier opens the carrier CONNECT; dial, when set, replaces the HTTP/2 transport's TCP dial (the tunnel).
func dialHTTPCarrier(ctx context.Context, endpoint DataCarrierEndpointConfig, h3 bool, dial func(context.Context, string, string) (net.Conn, error)) (io.ReadWriteCloser, DataCarrierIdentity, error) {
	if ctx == nil {
		return nil, DataCarrierIdentity{}, ErrInvalidDataCarrierEndpoint
	}
	if err := endpoint.validateClient(); err != nil {
		return nil, DataCarrierIdentity{}, err
	}
	tlsConfig, err := clientTLSConfig(endpoint.TLS, endpoint.Address)
	if err != nil {
		return nil, DataCarrierIdentity{}, err
	}
	var transport carrierRoundTripper
	// remote is the edge address the transport reached; the lifecycle log names it.
	var remote atomic.Pointer[net.Addr]
	var quicConnection atomic.Pointer[quic.Conn]
	if h3 {
		tlsConfig.NextProtos = []string{"h3"}
		quicConfig := defaultQUICConfig()
		quicConfig.MaxIncomingUniStreams = 3
		quicConfig.EnableDatagrams = true // UDP tunnels (udpflow); HTTP/3 itself does not use them
		rt := &http3.Transport{TLSClientConfig: tlsConfig, QUICConfig: quicConfig, Dial: func(dialCtx context.Context, addr string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
			dialCtx, cancelDial := withDialDeadline(dialCtx, ctx)
			defer cancelDial()
			connection, err := dialVerified(dialCtx, endpoint.Verified, addr, func(ctx context.Context, address string) (*quic.Conn, error) {
				return quicdial.Dial(ctx, address, tlsCfg, cfg, true)
			})
			if err == nil {
				address := connection.RemoteAddr()
				remote.Store(&address)
				quicConnection.Store(connection)
			}
			return connection, err
		}}
		transport = carrierRoundTripper{RoundTripper: rt, close: rt.Close}
	} else {
		tlsConfig.NextProtos = []string{"h2"}
		protocols := new(http.Protocols)
		protocols.SetHTTP2(true)
		rt := &http.Transport{TLSClientConfig: tlsConfig, Protocols: protocols, DialContext: dial}
		if dial == nil {
			// The address the edge last verified at, so the fallback for a network without UDP also works while DNS is
			// down. Through the tunnel, the tunnel's own dial does that and net/http runs the pinned TLS over it.
			cachedDial := httptransport.CachedDialTLS(carrierDial, tlsConfig)
			rt.DialTLSContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
				dialCtx, cancelDial := withDialDeadline(dialCtx, ctx)
				defer cancelDial()
				return dialVerified(dialCtx, endpoint.Verified, address, func(ctx context.Context, address string) (net.Conn, error) {
					return cachedDial(ctx, network, address)
				})
			}
		}
		transport = carrierRoundTripper{RoundTripper: rt, close: func() error { rt.CloseIdleConnections(); return nil }}
	}
	requestCtx, cancel := context.WithCancel(httptrace.WithClientTrace(context.WithoutCancel(ctx), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		address := info.Conn.RemoteAddr()
		remote.Store(&address)
	}}))
	stopStagingCancel := context.AfterFunc(ctx, cancel)
	defer stopStagingCancel()
	reader, writer := io.Pipe()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodConnect, "https://"+endpoint.Address+httpCarrierPath, reader)
	if err != nil {
		cancel()
		_ = reader.Close()
		_ = writer.Close()
		_ = transport.close()
		return nil, DataCarrierIdentity{}, err
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		cancel()
		_ = reader.Close()
		_ = writer.Close()
		_ = transport.close()
		if ctx.Err() != nil {
			return nil, DataCarrierIdentity{}, ctx.Err()
		}
		return nil, DataCarrierIdentity{}, &HTTPCarrierFailure{Stage: "round_trip", Cause: errors.Join(ErrDataCarrierTLS, err)}
	}
	wantALPN := "h2"
	if h3 {
		wantALPN = "h3"
	}
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || resp.TLS.NegotiatedProtocol != wantALPN {
		_ = resp.Body.Close()
		cancel()
		_ = writer.Close()
		_ = transport.close()
		stage := "connect_status"
		if resp.StatusCode == http.StatusOK {
			stage = "alpn"
		}
		return nil, DataCarrierIdentity{}, &HTTPCarrierFailure{Stage: stage, Status: resp.StatusCode, Cause: ErrDataCarrierTLS}
	}
	identity, err := bindPeer(endpoint, *resp.TLS)
	if err != nil {
		_ = resp.Body.Close()
		cancel()
		_ = writer.Close()
		_ = transport.close()
		return nil, DataCarrierIdentity{}, err
	}
	if !stopStagingCancel() {
		_ = resp.Body.Close()
		cancel()
		_ = writer.Close()
		_ = transport.close()
		return nil, DataCarrierIdentity{}, ctx.Err()
	}
	var connectionContext context.Context
	if connection := quicConnection.Load(); connection != nil {
		connectionContext = connection.Context()
	}
	var datagrams *udpflow.Mux
	if connection := quicConnection.Load(); connection != nil {
		if support := connection.ConnectionState().SupportsDatagrams; support.Local && support.Remote {
			datagrams = udpflow.NewMux(connectionContext, connection)
		}
	}
	link := &httpCarrierLink{datagrams: datagrams, reader: resp.Body, writer: writer, cancel: cancel, closeTransport: transport.close, end: quicend.NewLink(connectionContext, http3PeerError)}
	if address := remote.Load(); address != nil {
		link.remote = *address
	}
	return link, identity, nil
}

// carrierDial opens the TCP connection under the HTTP/2 leg, with a resolver of its own (dnscap.New); tests replace it.
var carrierDial = func(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{Resolver: dnscap.New()}).DialContext(ctx, network, address)
}

type carrierRoundTripper struct {
	http.RoundTripper
	close func() error
}

type httpCarrierLink struct {
	reader         io.ReadCloser
	writer         *io.PipeWriter
	cancel         context.CancelFunc
	closeTransport func() error
	remote         net.Addr
	end            *quicend.Link
	datagrams      *udpflow.Mux
	once           sync.Once
	err            error
}

func (l *httpCarrierLink) RemoteAddr() net.Addr { return l.remote }

// Datagrams is nil when the carrier has none (HTTP/2, or an edge without them).
func (l *httpCarrierLink) Datagrams() *udpflow.Mux { return l.datagrams }
func (l *httpCarrierLink) endCause() string        { return l.end.Cause() }
func (l *httpCarrierLink) Read(p []byte) (int, error) {
	n, err := l.reader.Read(p)
	l.end.Observe(err)
	return n, err
}
func (l *httpCarrierLink) Write(p []byte) (int, error) {
	n, err := l.writer.Write(p)
	l.end.Observe(err)
	return n, err
}
func (l *httpCarrierLink) Close() error {
	l.once.Do(func() {
		l.end.Seal(false)
		l.cancel()
		if err := l.writer.Close(); err != nil {
			l.err = err
		}
		if err := l.reader.Close(); err != nil && l.err == nil {
			l.err = err
		}
		if err := l.closeTransport(); err != nil && l.err == nil {
			l.err = err
		}
	})
	return l.err
}
