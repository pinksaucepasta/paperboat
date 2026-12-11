package connector

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	quic "github.com/quic-go/quic-go"
)

func TestDataCarrierEndpointRejectsUnverifiedServerConfig(t *testing.T) {
	_, serverConfig, _ := testDataCarrierCertificates(t)
	base := serverConfig.Clone()
	base.ClientAuth = tls.VerifyClientCertIfGiven
	if err := validateTLSConfig(base, true); !errors.Is(err, ErrDataCarrierTLS) {
		t.Fatalf("weak server client-auth error = %v, want TLS authentication error", err)
	}
}

func TestDataCarrierEndpointPeerBindingRejectsUnexpectedIdentity(t *testing.T) {
	identity := testDataCarrierIdentity()
	expected := identity
	expected.HostID = "host-other"
	endpoint := DataCarrierEndpointConfig{PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }, ExpectedIdentity: expected}
	if _, err := bindPeer(endpoint, tls.ConnectionState{}); !errors.Is(err, ErrDataCarrierTLS) {
		t.Fatalf("unexpected peer identity error = %v, want TLS authentication error", err)
	}
}

func TestDataCarrierPeerBindingFailureIsSafeAndTyped(t *testing.T) {
	secret := errors.New("private peer identity detail")
	endpoint := DataCarrierEndpointConfig{PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return DataCarrierIdentity{}, secret }}
	_, err := bindPeer(endpoint, tls.ConnectionState{})
	if !errors.Is(err, ErrDataCarrierTLS) || !errors.Is(err, secret) {
		t.Fatalf("peer binding sentinels or cause were lost: %v", err)
	}
	var diagnostic interface {
		DiagnosticStage() string
		DiagnosticCode() string
	}
	if !errors.As(err, &diagnostic) || diagnostic.DiagnosticStage() != "peer_authority" || diagnostic.DiagnosticCode() != "peer_authority_failed" {
		t.Fatalf("peer authority classification missing: %T", err)
	}
	if strings.Contains(err.Error(), secret.Error()) {
		t.Fatalf("raw peer binding failure escaped: %v", err)
	}
	dialErr := &TransportDialError{Transport: Transport(secret.Error()), Err: err}
	if !errors.Is(dialErr, secret) || !errors.Is(dialErr, ErrDataCarrierTLS) || !errors.As(dialErr, &diagnostic) {
		t.Fatalf("transport wrapper lost identity failure: %v", dialErr)
	}
	if dialErr.Error() != "connector transport failed" || strings.Contains(dialErr.Error(), secret.Error()) {
		t.Fatalf("transport error is not privacy-safe: %q", dialErr.Error())
	}
	fault := errorreport.ProjectFault(context.Background(), "paperboat-daemon", "peer_stream", "peer_connect", "transport_failed", dialErr)
	if fault.Stage != "peer_authority" || fault.Code != "peer_authority_failed" {
		t.Fatalf("peer authority phase did not override transport wrapper: %+v", fault)
	}
}

func TestDataCarrierEndpointClientAuthVerifierRules(t *testing.T) {
	_, serverConfig, _ := testDataCarrierCertificates(t)
	for _, tc := range []struct {
		auth tls.ClientAuthType
		want bool
	}{
		{auth: tls.VerifyClientCertIfGiven, want: true},
		{auth: tls.RequireAnyClientCert, want: false},
	} {
		config := serverConfig.Clone()
		config.ClientAuth = tc.auth
		config.VerifyConnection = func(tls.ConnectionState) error { return nil }
		err := validateTLSConfig(config, true)
		if (err != nil) != tc.want {
			t.Fatalf("client auth %v error = %v, rejected = %v, want rejected %v", tc.auth, err, err != nil, tc.want)
		}
	}
}

func TestDataCarrierEndpointTCPAuthenticatedRoundTrip(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()

	config := testDataCarrierConfig()
	identity := testDataCarrierIdentity()
	serverResult := make(chan struct {
		carrier *DataCarrier
		err     error
	}, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			serverResult <- struct {
				carrier *DataCarrier
				err     error
			}{err: err}
			return
		}
		tlsConnection := tls.Server(connection, serverTLS.Clone())
		err = tlsConnection.HandshakeContext(ctx)
		if err == nil {
			var carrier *DataCarrier
			carrier, err = NewDataCarrierClient(ctx, tlsConnection, config, identity)
			serverResult <- struct {
				carrier *DataCarrier
				err     error
			}{carrier: carrier, err: err}
			return
		}
		_ = connection.Close()
		serverResult <- struct {
			carrier *DataCarrier
			err     error
		}{err: err}
	}()

	link, err := DialTCPMux(ctx, DataCarrierEndpointConfig{Address: listener.Addr().String(), TLS: clientTLS, PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }, ExpectedIdentity: identity})
	if err != nil {
		t.Fatalf("dial TCP carrier: %v", err)
	}
	client, err := NewDataCarrierServer(ctx, link, config, DataCarrierAdmission{Identity: identity, Authorize: func(context.Context, StreamOpen) error { return nil }})
	if err != nil {
		_ = link.Close()
		t.Fatalf("new TCP client carrier: %v", err)
	}
	result := <-serverResult
	if result.err != nil {
		_ = client.Close()
		t.Fatalf("new TCP server carrier: %v", result.err)
	}
	server := result.carrier
	defer client.Close()
	defer server.Close()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("client ping: %v", err)
	}
	open := testDataCarrierStreamOpen("route-a", "endpoint-tcp")
	stream, err := server.OpenStream(ctx, open)
	if err != nil {
		t.Fatalf("edge open TCP stream: %v", err)
	}
	accepted, metadata, err := client.AcceptStream(ctx)
	if err != nil {
		t.Fatalf("connector accept TCP stream: %v", err)
	}
	if metadata != open {
		t.Fatalf("TCP metadata = %+v, want %+v", metadata, open)
	}
	const body = "authenticated-tcp-carrier-body"
	if _, err := io.WriteString(stream, body); err != nil {
		t.Fatalf("write TCP body: %v", err)
	}
	_ = stream.Close()
	got, err := io.ReadAll(accepted)
	if err != nil {
		t.Fatalf("read TCP body: %v", err)
	}
	_ = accepted.Close()
	if string(got) != body {
		t.Fatalf("TCP body = %q, want %q", got, body)
	}
}

func TestDataCarrierEndpointQUICAuthenticatedRoundTrip(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	packetConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatalf("listen UDP: %v", err)
	}
	config := testDataCarrierConfig()
	quicListener, err := quic.Listen(packetConn, serverTLS.Clone(), defaultQUICConfig())
	if err != nil {
		_ = packetConn.Close()
		t.Fatalf("listen QUIC: %v", err)
	}
	defer quicListener.Close()

	identity := testDataCarrierIdentity()
	serverResult := make(chan struct {
		carrier *DataCarrier
		err     error
	}, 1)
	go func() {
		connection, err := quicListener.Accept(ctx)
		if err != nil {
			serverResult <- struct {
				carrier *DataCarrier
				err     error
			}{err: err}
			return
		}
		session := newQUICDataCarrierSession(connection)
		carrier, err := NewDataCarrierClientWithSession(ctx, session, config, identity)
		serverResult <- struct {
			carrier *DataCarrier
			err     error
		}{carrier: carrier, err: err}
	}()

	session, err := DialQUIC(ctx, DataCarrierEndpointConfig{Address: quicListener.Addr().String(), TLS: clientTLS, PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }, ExpectedIdentity: identity})
	if err != nil {
		t.Fatalf("dial QUIC carrier: %v", err)
	}
	client, err := NewDataCarrierServerWithSession(ctx, session, config, DataCarrierAdmission{Identity: identity, Authorize: func(context.Context, StreamOpen) error { return nil }})
	if err != nil {
		_ = session.Close()
		t.Fatalf("new QUIC client carrier: %v", err)
	}
	result := <-serverResult
	if result.err != nil {
		_ = client.Close()
		t.Fatalf("new QUIC server carrier: %v", result.err)
	}
	server := result.carrier
	defer client.Close()
	defer server.Close()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("client QUIC ping: %v", err)
	}
	open := testDataCarrierStreamOpen("route-a", "endpoint-quic")
	stream, err := server.OpenStream(ctx, open)
	if err != nil {
		t.Fatalf("edge open QUIC stream: %v", err)
	}
	accepted, metadata, err := client.AcceptStream(ctx)
	if err != nil {
		t.Fatalf("connector accept QUIC stream: %v", err)
	}
	if metadata != open {
		t.Fatalf("QUIC metadata = %+v, want %+v", metadata, open)
	}
	const body = "independent-quic-stream-body"
	if _, err := io.WriteString(stream, body); err != nil {
		t.Fatalf("write QUIC body: %v", err)
	}
	_ = stream.Close()
	got, err := io.ReadAll(accepted)
	if err != nil {
		t.Fatalf("read QUIC body: %v", err)
	}
	_ = accepted.Close()
	if string(got) != body {
		t.Fatalf("QUIC body = %q, want %q", got, body)
	}
}

func TestDataCarrierEndpointTCPConnectionRefusedFallsBackToQUIC(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen TCP refusal address: %v", err)
	}
	tcpAddress := tcpListener.Addr().String()
	if err := tcpListener.Close(); err != nil {
		t.Fatalf("close TCP refusal address: %v", err)
	}

	packetConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatalf("listen UDP: %v", err)
	}
	defer packetConn.Close()
	quicListener, err := quic.Listen(packetConn, serverTLS.Clone(), defaultQUICConfig())
	if err != nil {
		t.Fatalf("listen QUIC: %v", err)
	}
	defer quicListener.Close()

	identity := testDataCarrierIdentity()
	carrierConfig := testDataCarrierConfig()
	endpoint := func(address string) DataCarrierEndpointConfig {
		return DataCarrierEndpointConfig{
			Address: address,
			TLS:     clientTLS,
			PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) {
				return identity, nil
			},
			ExpectedIdentity: identity,
		}
	}
	poolConfig := DataCarrierPoolConfig{
		MaximumCarriers: 1,
		QueueDepth:      1,
		Preferred:       TCPMux,
		Fallback:        QUIC,
		EdgeID:          "edge-a",
		FailureDomains:  []string{"domain-a"},
		Session:         identity,
		Carrier:         carrierConfig,
	}
	networkDialer := NewNetworkDialer(NetworkDialerConfig{
		TCPMux: endpoint(tcpAddress),
		QUIC:   endpoint(quicListener.Addr().String()),
	})
	var calls []Transport
	dialer := func(ctx context.Context, request DataCarrierDialRequest) (DataCarrierDialResult, error) {
		calls = append(calls, request.Transport)
		return networkDialer(ctx, request)
	}
	serverResult := make(chan struct {
		carrier *DataCarrier
		err     error
	}, 1)
	go func() {
		connection, err := quicListener.Accept(ctx)
		if err != nil {
			serverResult <- struct {
				carrier *DataCarrier
				err     error
			}{err: err}
			return
		}
		session := newQUICDataCarrierSession(connection)
		carrier, err := NewDataCarrierServerWithSession(ctx, session, carrierConfig, DataCarrierAdmission{
			Identity:  identity,
			Authorize: func(context.Context, StreamOpen) error { return nil },
		})
		serverResult <- struct {
			carrier *DataCarrier
			err     error
		}{carrier: carrier, err: err}
	}()

	pool, err := NewDataCarrierPool(ctx, poolConfig, dialer)
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	defer pool.Close()
	if err := pool.Connect(ctx); err != nil {
		t.Fatalf("connect with TCP fallback: %v", err)
	}
	if selected, ok := pool.SelectedTransport(); !ok || selected != QUIC {
		t.Fatalf("selected transport = %q, %v, want QUIC", selected, ok)
	}
	if len(calls) != 2 || calls[0] != TCPMux || calls[1] != QUIC {
		t.Fatalf("dial sequence = %v, want TCPMux/QUIC", calls)
	}
	select {
	case result := <-serverResult:
		if result.err != nil {
			t.Fatalf("new QUIC server carrier: %v", result.err)
		}
		defer result.carrier.Close()
	case <-ctx.Done():
		t.Fatalf("QUIC server did not accept fallback: %v", ctx.Err())
	}
}

func TestDataCarrierEndpointTLSFailureDoesNotFallback(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	clientTLS = clientTLS.Clone()
	clientTLS.RootCAs = x509.NewCertPool()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	handshakeResult := make(chan error, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			handshakeResult <- err
			return
		}
		tlsConnection := tls.Server(connection, serverTLS.Clone())
		err = tlsConnection.HandshakeContext(ctx)
		_ = connection.Close()
		handshakeResult <- err
	}()

	identity := testDataCarrierIdentity()
	dialer := NewNetworkDialer(NetworkDialerConfig{
		TCPMux: DataCarrierEndpointConfig{
			Address: listener.Addr().String(),
			TLS:     clientTLS,
			PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) {
				return identity, nil
			},
			ExpectedIdentity: identity,
		},
	})
	_, err = dialer(ctx, DataCarrierDialRequest{Transport: TCPMux, Identity: identity})
	if err == nil {
		t.Fatal("TLS failure unexpectedly succeeded")
	}
	var dialErr *TransportDialError
	if !errors.As(err, &dialErr) {
		t.Fatalf("dial error = %v, want TransportDialError", err)
	}
	if dialErr.Fallback {
		t.Fatalf("TLS failure marked fallback eligible: %v", err)
	}
	if dataCarrierDialFallbackEligible(dialErr.Err) {
		t.Fatalf("TLS failure classified as transient: %v", dialErr.Err)
	}
	select {
	case <-handshakeResult:
	case <-ctx.Done():
		t.Fatalf("TLS server handshake did not finish: %v", ctx.Err())
	}
}

func TestDataCarrierEndpointFallbackClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "timeout", err: dataCarrierTimeoutError{}, want: true},
		{name: "temporary", err: dataCarrierTemporaryError{}, want: true},
		{name: "connection refused", err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, want: true},
		{name: "eof", err: io.EOF, want: true},
		{name: "tls", err: ErrDataCarrierTLS, want: false},
		{name: "admission", err: ErrDataCarrierAdmission, want: false},
		{name: "endpoint", err: ErrInvalidDataCarrierEndpoint, want: false},
		{name: "protocol", err: errors.Join(ErrDataCarrierTLS, errors.New("negotiated ALPN")), want: false},
		{name: "canceled", err: context.Canceled, want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := dataCarrierDialFallbackEligible(test.err); got != test.want {
				t.Fatalf("fallback eligible = %v, want %v for %v", got, test.want, test.err)
			}
		})
	}
}

type dataCarrierTimeoutError struct{}

func (dataCarrierTimeoutError) Error() string   { return "data carrier timeout" }
func (dataCarrierTimeoutError) Timeout() bool   { return true }
func (dataCarrierTimeoutError) Temporary() bool { return false }

type dataCarrierTemporaryError struct{}

func (dataCarrierTemporaryError) Error() string   { return "temporary data carrier failure" }
func (dataCarrierTemporaryError) Timeout() bool   { return false }
func (dataCarrierTemporaryError) Temporary() bool { return true }

func testDataCarrierCertificates(t *testing.T) (clientTLS, serverTLS *tls.Config, pool *x509.CertPool) {
	t.Helper()
	caKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "paperboat test CA"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	caCertificate, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(caCertificate)
	makeCertificate := func(serial int64, commonName string, dnsNames []string, usages []x509.ExtKeyUsage) tls.Certificate {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate %s key: %v", commonName, err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: commonName}, DNSNames: dnsNames, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: usages, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}
		der, err := x509.CreateCertificate(rand.Reader, template, caCertificate, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create %s certificate: %v", commonName, err)
		}
		certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		certificate, err := tls.X509KeyPair(certificatePEM, keyPEM)
		if err != nil {
			t.Fatalf("load %s certificate: %v", commonName, err)
		}
		certificate.Certificate = append(certificate.Certificate, caDER)
		return certificate
	}
	serverCertificate := makeCertificate(2, "carrier-server", []string{"localhost"}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth})
	clientCertificate := makeCertificate(3, "carrier-client", nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth})
	serverTLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCertificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, NextProtos: []string{DataCarrierALPN}}
	clientTLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{clientCertificate}, RootCAs: pool, ServerName: "localhost", NextProtos: []string{DataCarrierALPN}}
	return clientTLS, serverTLS, pool
}

// udpBlackhole relays UDP between one client and target until blackhole is called, after which
// it drops every packet both ways, like a network path that silently died.
type udpBlackhole struct {
	conn    *net.UDPConn
	dropped atomic.Bool
}

func newUDPBlackhole(t *testing.T, target *net.UDPAddr) *udpBlackhole {
	t.Helper()
	front, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	back, err := net.DialUDP("udp", nil, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close(); _ = back.Close() })
	b := &udpBlackhole{conn: front}
	var client atomic.Pointer[net.UDPAddr]
	go func() {
		buffer := make([]byte, 64<<10)
		for {
			n, from, err := front.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			client.Store(from)
			if !b.dropped.Load() {
				_, _ = back.Write(buffer[:n])
			}
		}
	}()
	go func() {
		buffer := make([]byte, 64<<10)
		for {
			n, err := back.Read(buffer)
			if err != nil {
				return
			}
			if to := client.Load(); to != nil && !b.dropped.Load() {
				_, _ = front.WriteToUDP(buffer[:n], to)
			}
		}
	}()
	return b
}

// Audit T6: a QUIC carrier whose path goes silent closes after the QUIC idle timeout, kept short
// by keepalives, instead of hanging its streams for minutes.
func TestBlackholedQUICCarrierClosesAfterTheIdleTimeout(t *testing.T) {
	// 30 s survives a short host or path stall (10 s dropped streams) and still ends a dead carrier in seconds; the edge
	// (endpointQUICConfig) uses the same values, since the lower idle of the two peers applies.
	if quicMaxIdleTimeout != 30*time.Second || quicKeepAlivePeriod != 5*time.Second {
		t.Fatalf("QUIC liveness keepalive %s idle %s, want 5 s and 30 s", quicKeepAlivePeriod, quicMaxIdleTimeout)
	}
	defer func(keepAlive, idle time.Duration) { quicKeepAlivePeriod, quicMaxIdleTimeout = keepAlive, idle }(quicKeepAlivePeriod, quicMaxIdleTimeout)
	quicKeepAlivePeriod, quicMaxIdleTimeout = 100*time.Millisecond, 600*time.Millisecond

	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	packetConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer packetConn.Close()
	listener, err := quic.Listen(packetConn, serverTLS.Clone(), &quic.Config{MaxIdleTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if connection, err := listener.Accept(ctx); err == nil {
			<-ctx.Done()
			_ = connection.CloseWithError(0, "")
		}
	}()
	relay := newUDPBlackhole(t, packetConn.LocalAddr().(*net.UDPAddr))
	identity := testDataCarrierIdentity()
	session, err := DialQUIC(ctx, DataCarrierEndpointConfig{Address: relay.conn.LocalAddr().String(), TLS: clientTLS, PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }, ExpectedIdentity: identity})
	if err != nil {
		t.Fatal(err)
	}
	carrier, err := NewDataCarrierServerWithSession(ctx, session, testDataCarrierConfig(), DataCarrierAdmission{Identity: identity, Authorize: func(context.Context, StreamOpen) error { return nil }})
	if err != nil {
		_ = session.Close()
		t.Fatal(err)
	}
	defer carrier.Close()
	// Keepalives hold an idle but live carrier open well past the idle timeout.
	select {
	case <-carrier.Done():
		t.Fatal("idle live QUIC carrier closed")
	case <-time.After(1500 * time.Millisecond):
	}
	relay.dropped.Store(true)
	select {
	case <-carrier.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("blackholed QUIC carrier still open")
	}
}

// F21-168: a QUIC carrier takes as many concurrent edge-opened streams as the configured stream count.
// The connector's QUIC config capped the edge's incoming-stream credit at 16, so stream 17 onward waited
// for an earlier stream to close.
func TestDataCarrierEndpointQUICTakesTheConfiguredConcurrentStreams(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	packetConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatalf("listen UDP: %v", err)
	}
	config := DefaultDataCarrierConfig()
	quicListener, err := quic.Listen(packetConn, serverTLS.Clone(), &quic.Config{MaxIncomingStreams: int64(config.MaximumStreams + config.QueueDepth + 1)})
	if err != nil {
		_ = packetConn.Close()
		t.Fatalf("listen QUIC: %v", err)
	}
	defer quicListener.Close()
	identity := testDataCarrierIdentity()
	serverResult := make(chan *DataCarrier, 1)
	go func() {
		connection, err := quicListener.Accept(ctx)
		if err != nil {
			serverResult <- nil
			return
		}
		carrier, err := NewDataCarrierClientWithSession(ctx, newQUICDataCarrierSession(connection), config, identity)
		if err != nil {
			carrier = nil
		}
		serverResult <- carrier
	}()
	session, err := DialQUIC(ctx, DataCarrierEndpointConfig{Address: quicListener.Addr().String(), TLS: clientTLS, PeerBinding: func(tls.ConnectionState) (DataCarrierIdentity, error) { return identity, nil }, ExpectedIdentity: identity})
	if err != nil {
		t.Fatalf("dial QUIC carrier: %v", err)
	}
	client, err := NewDataCarrierServerWithSession(ctx, session, config, DataCarrierAdmission{Identity: identity, Authorize: func(context.Context, StreamOpen) error { return nil }})
	if err != nil {
		t.Fatalf("new QUIC client carrier: %v", err)
	}
	server := <-serverResult
	if server == nil {
		t.Fatal("new QUIC server carrier failed")
	}
	defer client.Close()
	defer server.Close()
	go func() {
		for {
			if _, _, err := client.AcceptStream(ctx); err != nil {
				return
			}
		}
	}()
	streams := 100
	opened := make(chan error, streams)
	for i := 0; i < streams; i++ {
		go func() {
			_, err := server.OpenStream(ctx, testDataCarrierStreamOpen("route-a", fmt.Sprintf("held-%d", i)))
			opened <- err
		}()
	}
	for i := 0; i < streams; i++ {
		select {
		case err := <-opened:
			if err != nil {
				t.Fatalf("stream %d of %d held at once: %v", i+1, streams, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d streams could be open at once; the QUIC stream credit is below the carrier's stream count", i, streams)
		}
	}
}
