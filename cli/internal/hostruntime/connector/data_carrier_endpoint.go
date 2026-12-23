package connector

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/neterr"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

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
	Verified         netip.Addr // where the server verified this edge answers, dialed before Address; TLS verifies the same name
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
// The receive windows are what the edge may send before it hears from this machine. The whole carrier is one QUIC
// stream (yamux over CONNECT), so quic-go's own start (512 KiB a stream) and maximum (6 MiB) would be shared by
// everything the machine receives; yamux bounds each stream inside it.
func defaultQUICConfig() *quic.Config {
	return &quic.Config{
		MaxIdleTimeout: quicMaxIdleTimeout, KeepAlivePeriod: quicKeepAlivePeriod,
		MaxIncomingStreams: int64(defaultDataCarrierStreams + defaultDataCarrierQueue + 1), MaxIncomingUniStreams: 0,
		InitialStreamReceiveWindow: 4 << 20, MaxStreamReceiveWindow: 16 << 20,
		InitialConnectionReceiveWindow: 16 << 20, MaxConnectionReceiveWindow: 32 << 20,
	}
}
