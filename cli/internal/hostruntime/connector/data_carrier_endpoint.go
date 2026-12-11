package connector

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/quicdial"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
)

// DataCarrierALPN identifies the authenticated connector-v1 carrier
// handshake. TLS verification remains the caller's trust boundary; this
// package rejects an unverified or non-mutual configuration before dialing.
const DataCarrierALPN = connectorprotocol.CarrierALPN

// DataCarrierPeerBinding maps the verified peer certificate to the exact
// connector-v1 control-session identity expected by the caller. A trusted
// certificate alone is not authorization to claim another host, tunnel, or
// generation.
type DataCarrierPeerBinding func(tls.ConnectionState) (DataCarrierIdentity, error)

var (
	ErrInvalidDataCarrierEndpoint = errors.New("invalid data carrier endpoint configuration")
	ErrDataCarrierTLS             = errors.New("data carrier TLS authentication failed")
)

type dataCarrierPeerAuthorityFailure struct{ cause error }

func (*dataCarrierPeerAuthorityFailure) Error() string { return "connector peer identity rejected" }
func (e *dataCarrierPeerAuthorityFailure) Unwrap() []error {
	return []error{ErrDataCarrierTLS, e.cause}
}
func (*dataCarrierPeerAuthorityFailure) DiagnosticStage() string { return "peer_authority" }
func (*dataCarrierPeerAuthorityFailure) DiagnosticCode() string  { return "peer_authority_failed" }

// DataCarrierEndpointConfig describes one real network endpoint. A TLS
// configuration is required for both transports and must authenticate both
// peers. The caller may use RootCAs/ClientCAs or a custom VerifyConnection
// policy such as the endpointidentity package.
type DataCarrierEndpointConfig struct {
	Address          string
	TLS              *tls.Config
	PeerBinding      DataCarrierPeerBinding
	ExpectedIdentity DataCarrierIdentity
}

func (c DataCarrierEndpointConfig) validateClient() error {
	if strings.TrimSpace(c.Address) == "" || c.TLS == nil || c.PeerBinding == nil {
		return ErrInvalidDataCarrierEndpoint
	}
	if err := validateTLSConfig(c.TLS, false); err != nil {
		return err
	}
	if c.ExpectedIdentity != (DataCarrierIdentity{}) {
		if err := c.ExpectedIdentity.validate(); err != nil {
			return err
		}
	}
	return nil
}

func validateTLSConfig(base *tls.Config, server bool) error {
	if base == nil {
		return ErrInvalidDataCarrierEndpoint
	}
	config := base.Clone()
	if config.MinVersion != 0 && config.MinVersion < tls.VersionTLS13 {
		return fmt.Errorf("%w: TLS 1.3 or newer is required", ErrDataCarrierTLS)
	}
	if config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13 {
		return fmt.Errorf("%w: TLS 1.3 is required", ErrDataCarrierTLS)
	}
	if server {
		if len(config.Certificates) == 0 && config.GetCertificate == nil && config.GetConfigForClient == nil {
			return fmt.Errorf("%w: server certificate is required", ErrDataCarrierTLS)
		}
		if config.ClientAuth < tls.RequireAnyClientCert || config.ClientAuth == tls.VerifyClientCertIfGiven {
			return fmt.Errorf("%w: mutual client authentication is required", ErrDataCarrierTLS)
		}
		if config.ClientAuth != tls.RequireAndVerifyClientCert && config.VerifyConnection == nil && config.VerifyPeerCertificate == nil {
			return fmt.Errorf("%w: client certificate verification is required", ErrDataCarrierTLS)
		}
		return nil
	}
	if len(config.Certificates) == 0 && config.GetClientCertificate == nil {
		return fmt.Errorf("%w: client certificate is required", ErrDataCarrierTLS)
	}
	if config.InsecureSkipVerify && config.VerifyConnection == nil && config.VerifyPeerCertificate == nil {
		return fmt.Errorf("%w: insecure server verification is not allowed", ErrDataCarrierTLS)
	}
	return nil
}

func clientTLSConfig(base *tls.Config, address string) (*tls.Config, error) {
	if err := validateTLSConfig(base, false); err != nil {
		return nil, err
	}
	config := base.Clone()
	if config.MinVersion == 0 {
		config.MinVersion = tls.VersionTLS13
	}
	if config.ServerName == "" {
		host, _, err := net.SplitHostPort(address)
		if err == nil {
			config.ServerName = host
		} else {
			config.ServerName = address
		}
	}
	config.NextProtos = appendALPN(config.NextProtos)
	return config, nil
}

func appendALPN(protocols []string) []string {
	_ = protocols
	return []string{DataCarrierALPN}
}

func bindPeer(endpoint DataCarrierEndpointConfig, state tls.ConnectionState) (DataCarrierIdentity, error) {
	if endpoint.PeerBinding == nil {
		return DataCarrierIdentity{}, fmt.Errorf("%w: peer binding is required", ErrDataCarrierTLS)
	}
	identity, err := endpoint.PeerBinding(state)
	if err != nil {
		return DataCarrierIdentity{}, &dataCarrierPeerAuthorityFailure{cause: err}
	}
	if err := identity.validate(); err != nil {
		return DataCarrierIdentity{}, &dataCarrierPeerAuthorityFailure{cause: err}
	}
	if endpoint.ExpectedIdentity != (DataCarrierIdentity{}) && identity != endpoint.ExpectedIdentity {
		return DataCarrierIdentity{}, &dataCarrierPeerAuthorityFailure{cause: ErrDataCarrierAdmission}
	}
	return identity, nil
}

// DialTCPMux establishes a mutually authenticated TLS TCP carrier. The
// returned link is ready for NewDataCarrierClient and therefore uses one
// yamux session for independently opened data streams.
func DialTCPMux(ctx context.Context, endpoint DataCarrierEndpointConfig) (io.ReadWriteCloser, error) {
	connection, _, err := dialTCPMux(ctx, endpoint)
	return connection, err
}

func dialTCPMux(ctx context.Context, endpoint DataCarrierEndpointConfig) (io.ReadWriteCloser, DataCarrierIdentity, error) {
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
	dialer := tls.Dialer{Config: tlsConfig}
	connection, err := dialer.DialContext(ctx, "tcp", endpoint.Address)
	if err != nil {
		return nil, DataCarrierIdentity{}, fmt.Errorf("%w: TCP carrier dial: %w", ErrDataCarrierTLS, err)
	}
	tlsConnection, ok := connection.(*tls.Conn)
	if !ok {
		_ = connection.Close()
		return nil, DataCarrierIdentity{}, fmt.Errorf("%w: TCP dial did not return TLS", ErrDataCarrierTLS)
	}
	state := tlsConnection.ConnectionState()
	if state.NegotiatedProtocol != DataCarrierALPN {
		_ = connection.Close()
		return nil, DataCarrierIdentity{}, fmt.Errorf("%w: negotiated ALPN %q", ErrDataCarrierTLS, state.NegotiatedProtocol)
	}
	identity, err := bindPeer(endpoint, state)
	if err != nil {
		_ = connection.Close()
		return nil, DataCarrierIdentity{}, err
	}
	return connection, identity, nil
}

// DialQUIC establishes a mutually authenticated QUIC connection. Each
// DataCarrierSession stream operation maps directly to an independent native
// QUIC bidirectional stream, so unrelated requests do not share a byte-level
// head-of-line queue.
func DialQUIC(ctx context.Context, endpoint DataCarrierEndpointConfig) (DataCarrierSession, error) {
	session, _, err := dialQUIC(ctx, endpoint)
	return session, err
}

func dialQUIC(ctx context.Context, endpoint DataCarrierEndpointConfig) (DataCarrierSession, DataCarrierIdentity, error) {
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
	connection, err := quicdial.Dial(ctx, endpoint.Address, tlsConfig, defaultQUICConfig(), false)
	if err != nil {
		return nil, DataCarrierIdentity{}, fmt.Errorf("%w: QUIC carrier dial: %w", ErrDataCarrierTLS, err)
	}
	state := connection.ConnectionState().TLS
	if state.NegotiatedProtocol != DataCarrierALPN {
		_ = connection.CloseWithError(0, "invalid carrier ALPN")
		return nil, DataCarrierIdentity{}, fmt.Errorf("%w: negotiated ALPN %q", ErrDataCarrierTLS, state.NegotiatedProtocol)
	}
	identity, err := bindPeer(endpoint, state)
	if err != nil {
		_ = connection.CloseWithError(0, "peer binding rejected")
		return nil, DataCarrierIdentity{}, err
	}
	return newQUICDataCarrierSession(connection), identity, nil
}

// NetworkDialerConfig configures the two supported pool transports.
//
// NewNetworkDialer routes the two supported pool transports to their real
// endpoint. It intentionally has no TCP-dedicated or implicit transport path.
type NetworkDialerConfig struct {
	TCPMux DataCarrierEndpointConfig
	QUIC   DataCarrierEndpointConfig
	// Tunnel, when its URL is set, carries the HTTP/2 carrier (TCPMux's exact pinned mTLS) through the edge's HTTPS
	// tunnel after the direct HTTP/2 dial fails: networks that allow only proxied or inspected 443.
	Tunnel carriertunnel.DialConfig
}

func NewNetworkDialer(config NetworkDialerConfig) DataCarrierDialer {
	return func(ctx context.Context, request DataCarrierDialRequest) (DataCarrierDialResult, error) {
		var (
			link    io.ReadWriteCloser
			session DataCarrierSession
			err     error
		)
		switch request.Transport {
		case TCPMux:
			var peerIdentity DataCarrierIdentity
			link, peerIdentity, err = dialTCPMux(ctx, config.TCPMux)
			if err == nil {
				if request.Identity != (DataCarrierIdentity{}) && peerIdentity != request.Identity {
					closeErr := link.Close()
					return DataCarrierDialResult{}, newTransportDialError(TCPMux, &dataCarrierPeerAuthorityFailure{cause: errors.Join(ErrDataCarrierAdmission, closeErr)})
				}
				return DataCarrierDialResult{Link: link, PeerIdentity: peerIdentity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
			}
		case QUIC:
			var peerIdentity DataCarrierIdentity
			session, peerIdentity, err = dialQUIC(ctx, config.QUIC)
			if err == nil {
				if request.Identity != (DataCarrierIdentity{}) && peerIdentity != request.Identity {
					closeErr := session.Close()
					return DataCarrierDialResult{}, newTransportDialError(QUIC, &dataCarrierPeerAuthorityFailure{cause: errors.Join(ErrDataCarrierAdmission, closeErr)})
				}
				return DataCarrierDialResult{Session: session, PeerIdentity: peerIdentity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
			}
		default:
			err = ErrInvalidDataCarrierEndpoint
		}
		if err != nil {
			return DataCarrierDialResult{}, newTransportDialError(request.Transport, err)
		}
		return DataCarrierDialResult{}, ErrInvalidDataCarrierEndpoint
	}
}

func newTransportDialError(transport Transport, err error) *TransportDialError {
	return &TransportDialError{Transport: transport, Err: err, Fallback: dataCarrierDialFallbackEligible(err)}
}

// dataCarrierDialFallbackEligible classifies only failures that are safe to
// retry on the other transport.  Authentication, admission, endpoint, and
// protocol errors are terminal even when their text mentions a network
// operation.  A context deadline is also terminal because the caller's
// overall operation has expired.
func dataCarrierDialFallbackEligible(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrInvalidDataCarrierEndpoint) || errors.Is(err, ErrDataCarrierAdmission) {
		return false
	}
	if errors.Is(err, io.EOF) || neterr.Refused(err) {
		return true
	}
	var networkErr interface {
		Timeout() bool
		Temporary() bool
	}
	return errors.As(err, &networkErr) && (networkErr.Timeout() || networkErr.Temporary())
}

// QUIC carriers' liveness is QUIC's own: a keepalive every quicKeepAlivePeriod and close after
// quicMaxIdleTimeout without a packet from the edge (audit T6; 2 minutes before). The idle timeout in
// effect is the lower of the two peers', so the edge's endpointQUICConfig uses the same values.
// quic-go keeps one keepalive PING in flight and resends it by loss recovery, so only the idle timeout
// sets how long a stall may last: 10-15 s dropped every stream on short host or path stalls.
// Prior art: Teleport proxy peering QUIC 30 s idle, 5 s keepalive (lib/proxy/peer/quic/quic.go).
var (
	quicKeepAlivePeriod = 5 * time.Second
	quicMaxIdleTimeout  = 30 * time.Second
)

// The edge opens every stream of a carrier, so the incoming-stream credit here is the carrier's stream
// count (the edge grants its side the same: streams + queue + 1); 16 let only 16 be open at once.
func defaultQUICConfig() *quic.Config {
	return &quic.Config{MaxIdleTimeout: quicMaxIdleTimeout, KeepAlivePeriod: quicKeepAlivePeriod, MaxIncomingStreams: int64(defaultDataCarrierStreams + defaultDataCarrierQueue + 1), MaxIncomingUniStreams: 0}
}

type quicDataCarrierSession struct {
	connection *quic.Conn
	done       chan struct{}
	once       sync.Once
	err        error
}

func newQUICDataCarrierSession(connection *quic.Conn) DataCarrierSession {
	return &quicDataCarrierSession{connection: connection, done: make(chan struct{})}
}

func (s *quicDataCarrierSession) OpenStream(ctx context.Context) (DataCarrierStreamLink, error) {
	if s == nil || s.connection == nil || ctx == nil {
		return nil, ErrInvalidDataCarrierEndpoint
	}
	stream, err := s.connection.OpenStreamSync(ctx)
	if err != nil {
		if s.closed() {
			return nil, ErrDataCarrierClosed
		}
		return nil, err
	}
	return stream, nil
}

func (s *quicDataCarrierSession) AcceptStream(ctx context.Context) (DataCarrierStreamLink, error) {
	if s == nil || s.connection == nil || ctx == nil {
		return nil, ErrInvalidDataCarrierEndpoint
	}
	stream, err := s.connection.AcceptStream(ctx)
	if err != nil {
		if s.closed() {
			return nil, ErrDataCarrierClosed
		}
		return nil, err
	}
	return stream, nil
}

func (s *quicDataCarrierSession) Ping(ctx context.Context) error {
	if s == nil || s.connection == nil || ctx == nil {
		return ErrInvalidDataCarrierEndpoint
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return ErrDataCarrierClosed
	case <-s.connection.HandshakeComplete():
		return nil
	case <-s.connection.Context().Done():
		return ErrDataCarrierClosed
	}
}

func (s *quicDataCarrierSession) RemoteAddr() net.Addr {
	if s == nil || s.connection == nil {
		return nil
	}
	return s.connection.RemoteAddr()
}

func (s *quicDataCarrierSession) Close() error {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		close(s.done)
		if s.connection != nil {
			s.err = s.connection.CloseWithError(0, "carrier closed")
		}
	})
	return s.err
}

func (s *quicDataCarrierSession) endCause() string {
	if s.connection == nil {
		return ""
	}
	return quicend.Cause(context.Cause(s.connection.Context()))
}

func (s *quicDataCarrierSession) CloseChan() <-chan struct{} {
	if s == nil {
		return closedDataCarrierChannel()
	}
	return s.done
}

func (s *quicDataCarrierSession) closed() bool {
	if s == nil || s.done == nil {
		return true
	}
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}
