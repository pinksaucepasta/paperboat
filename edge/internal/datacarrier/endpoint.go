package datacarrier

import (
	"cmp"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	quic "github.com/quic-go/quic-go"
)

// DataCarrierALPN is negotiated by both real carrier transports. TLS
// certificate and peer-identity validation remains the caller's trust
// boundary, but this package rejects configurations that do not authenticate
// both sides.
const DataCarrierALPN = connectorprotocol.CarrierALPN

var (
	ErrInvalidEndpoint = errors.New("invalid data carrier endpoint configuration")
	ErrCarrierTLS      = errors.New("data carrier TLS authentication failed")
)

// PeerBinding maps the verified peer certificate to the exact connector-v1
// control-session identity. A trusted certificate by itself cannot claim a
// different account, host, tunnel, or generation.
type PeerBinding func(tls.ConnectionState) (Identity, error)

// EndpointConfig describes a listener address and its mutual-TLS policy.
// TLS 1.3 is required. A caller may use normal RootCAs/ClientCAs validation or
// an explicit VerifyConnection/VerifyPeerCertificate policy.
type EndpointConfig struct {
	Address     string
	TLS         *tls.Config
	PeerBinding PeerBinding
}

func (e EndpointConfig) validateServer() error {
	if strings.TrimSpace(e.Address) == "" || e.TLS == nil || e.PeerBinding == nil {
		return ErrInvalidEndpoint
	}
	if err := validateEndpointTLS(e.TLS, true); err != nil {
		return err
	}
	return nil
}

func validateEndpointTLS(base *tls.Config, server bool) error {
	if base == nil {
		return ErrInvalidEndpoint
	}
	config := base.Clone()
	if config.MinVersion != 0 && config.MinVersion < tls.VersionTLS13 {
		return fmt.Errorf("%w: TLS 1.3 or newer is required", ErrCarrierTLS)
	}
	if config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13 {
		return fmt.Errorf("%w: TLS 1.3 is required", ErrCarrierTLS)
	}
	if !server {
		if len(config.Certificates) == 0 && config.GetClientCertificate == nil {
			return fmt.Errorf("%w: client certificate is required", ErrCarrierTLS)
		}
		if config.InsecureSkipVerify && config.VerifyConnection == nil && config.VerifyPeerCertificate == nil {
			return fmt.Errorf("%w: insecure server verification is not allowed", ErrCarrierTLS)
		}
		return nil
	}
	if len(config.Certificates) == 0 && config.GetCertificate == nil && config.GetConfigForClient == nil {
		return fmt.Errorf("%w: server certificate is required", ErrCarrierTLS)
	}
	if config.ClientAuth < tls.RequireAnyClientCert || config.ClientAuth == tls.VerifyClientCertIfGiven {
		return fmt.Errorf("%w: mutual client authentication is required", ErrCarrierTLS)
	}
	if config.ClientAuth != tls.RequireAndVerifyClientCert && config.VerifyConnection == nil && config.VerifyPeerCertificate == nil {
		return fmt.Errorf("%w: client certificate verification is required", ErrCarrierTLS)
	}
	return nil
}

func serverTLSConfig(base *tls.Config) (*tls.Config, error) {
	if err := validateEndpointTLS(base, true); err != nil {
		return nil, err
	}
	config := base.Clone()
	if config.MinVersion == 0 {
		config.MinVersion = tls.VersionTLS13
	}
	config.NextProtos = appendEndpointALPN(config.NextProtos)
	return config, nil
}

func appendEndpointALPN(protocols []string) []string {
	_ = protocols
	return []string{DataCarrierALPN}
}

func bindEndpointPeer(endpoint EndpointConfig, state tls.ConnectionState) (Identity, error) {
	if endpoint.PeerBinding == nil {
		return Identity{}, fmt.Errorf("%w: peer binding is required", ErrCarrierTLS)
	}
	identity, err := endpoint.PeerBinding(state)
	if err != nil {
		return Identity{}, carrierFailure{sentinel: ErrCarrierTLS, cause: err}
	}
	if err := identity.Validate(); err != nil {
		return Identity{}, fmt.Errorf("%w: peer binding returned invalid identity", ErrCarrierTLS)
	}
	return identity, nil
}

// quic-go keeps one keepalive PING in flight and lets loss recovery (PTO probes) resend it, so a shorter keepalive
// adds no tolerance; only the idle timeout decides how long a silent path may last. 10 s dropped every stream on
// any >10 s host stall. Prior art: Teleport proxy peering QUIC 30 s idle, 5 s keepalive (lib/proxy/peer/quic/quic.go).
func endpointQUICConfig(config Config) *quic.Config {
	idle := cmp.Or(config.QUICIdleTimeout, defaultQUICIdleTimeout) // keepalive at a sixth of the idle: 30 s idle, 5 s keepalive
	return &quic.Config{
		MaxIdleTimeout:                 idle,
		KeepAlivePeriod:                min(config.KeepAliveInterval, idle/6),
		MaxIncomingStreams:             int64(config.MaximumStreams + config.QueueDepth + 1),
		MaxIncomingUniStreams:          -1,
		InitialStreamReceiveWindow:     uint64(config.StreamWindow),
		MaxStreamReceiveWindow:         uint64(max(config.StreamWindow, connectorprotocol.DataCarrierMaxStreamWindow)),
		InitialConnectionReceiveWindow: connectionReceiveWindow(config),
		MaxConnectionReceiveWindow:     connectionReceiveWindow(config),
		EnableDatagrams:                true, // public UDP tunnels (Server.Datagrams); HTTP/3 itself uses none
	}
}

// connectionReceiveWindow bounds what one peer may have in flight to this process. Streams beyond
// the first 256 share that window instead of growing it, so 16384 streams cost no more memory.
func connectionReceiveWindow(config Config) uint64 {
	return uint64(config.StreamWindow) * uint64(min(config.MaximumStreams, 256)+config.QueueDepth+1)
}
