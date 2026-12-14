package datacarrier

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestEndpointClientAuthVerifierRules(t *testing.T) {
	_, serverTLS, _ := testEndpointCertificates(t)
	for _, tc := range []struct {
		auth tls.ClientAuthType
		want bool
	}{
		{auth: tls.NoClientCert, want: true},
		{auth: tls.VerifyClientCertIfGiven, want: true},
		{auth: tls.RequireAnyClientCert, want: false},
	} {
		config := serverTLS.Clone()
		config.ClientAuth = tc.auth
		config.VerifyConnection = func(tls.ConnectionState) error { return nil }
		err := validateEndpointTLS(config, true)
		if (err != nil) != tc.want {
			t.Fatalf("client auth %v error = %v, rejected = %v, want rejected %v", tc.auth, err, err != nil, tc.want)
		}
	}
}

func testEndpointCertificates(t *testing.T) (clientTLS, serverTLS *tls.Config, pool *x509.CertPool) {
	t.Helper()
	caPublic, caPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{SerialNumber: newSerial(t), Subject: pkix.Name{CommonName: "paperboat test CA"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPublic, caPrivate)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	caCertificate, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA certificate: %v", err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(caCertificate)
	makeCertificate := func(serial int64, commonName string, usages []x509.ExtKeyUsage) tls.Certificate {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate %s key: %v", commonName, err)
		}
		template := &x509.Certificate{SerialNumber: bigSerial(serial), Subject: pkix.Name{CommonName: commonName}, DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: usages, KeyUsage: x509.KeyUsageDigitalSignature}
		der, err := x509.CreateCertificate(rand.Reader, template, caCertificate, public, caPrivate)
		if err != nil {
			t.Fatalf("create %s certificate: %v", commonName, err)
		}
		privateDER, err := x509.MarshalPKCS8PrivateKey(private)
		if err != nil {
			t.Fatalf("marshal %s key: %v", commonName, err)
		}
		certificate, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
		if err != nil {
			t.Fatalf("load %s certificate: %v", commonName, err)
		}
		certificate.Certificate = append(certificate.Certificate, caDER)
		return certificate
	}
	serverCertificate := makeCertificate(2, "carrier-server", []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth})
	clientCertificate := makeCertificate(3, "carrier-client", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth})
	serverTLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCertificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, NextProtos: []string{DataCarrierALPN}}
	clientTLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{clientCertificate}, RootCAs: pool, ServerName: "localhost", NextProtos: []string{DataCarrierALPN}}
	return clientTLS, serverTLS, pool
}

func streamOpenForIdentity(identity Identity, routeID, requestID string) StreamOpen {
	return StreamOpen{
		Protocol:          connectorprotocol.ProtocolName,
		Version:           connectorprotocol.ProtocolVersion,
		AccountID:         identity.AccountID,
		TunnelID:          identity.TunnelID,
		ConnectorID:       identity.ConnectorID,
		SessionID:         identity.SessionID,
		ProcessGeneration: identity.ProcessGeneration,
		Generation:        identity.Generation,
		RouteID:           routeID,
		RequestID:         requestID,
		Kind:              "http",
	}
}

func newSerial(t *testing.T) *big.Int {
	t.Helper()
	return bigSerial(time.Now().UnixNano())
}

func bigSerial(value int64) *big.Int {
	return new(big.Int).SetInt64(value)
}

func TestTCPMuxListenerAcceptsMultiplePeerIdentities(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	config := testCarrierConfig(4)
	config.Identity = Identity{}
	first := testCarrierIdentity()
	second := first
	second.HostID = "host-b"
	second.TunnelID = "tunnel-b"
	second.ConnectorID = "connector-b"
	second.SessionID = "session-b"
	second.ProcessGeneration = 8
	second.Generation = 12
	identities := []Identity{first, second}
	var peerCalls atomic.Int32
	service, err := NewHTTPService(ctx, ServiceConfig{
		Carrier:        config,
		RebindInterval: time.Hour,
		TCP: &EndpointConfig{
			Address: "127.0.0.1:0",
			TLS:     serverTLS,
			PeerBinding: func(state tls.ConnectionState) (Identity, error) {
				if len(state.PeerCertificates) == 0 {
					return Identity{}, errors.New("peer certificate was not verified")
				}
				index := int(peerCalls.Add(1)) - 1
				if index < 0 || index >= len(identities) {
					return Identity{}, errors.New("unexpected peer")
				}
				return identities[index], nil
			},
		},
	})
	if err != nil {
		t.Fatalf("listen TCP: %v", err)
	}
	defer service.Close()

	connect := func(identity Identity) (*Server, *testClient) {
		t.Helper()
		tlsConfig := clientTLS.Clone()
		tlsConfig.NextProtos = []string{"h2"}
		transport := h2OnlyTransport(tlsConfig)
		t.Cleanup(transport.CloseIdleConnections)
		reader, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close() })
		req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, reader)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatalf("CONNECT TCP: %v", err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT status = %d, want 200", response.StatusCode)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		server, err := service.Accept(ctx)
		if err != nil {
			t.Fatalf("accept identity: %v", err)
		}
		clientConfig := config
		clientConfig.Identity = identity
		client, err := newTestClient(ctx, &testHTTPLink{Reader: response.Body, Writer: writer}, clientConfig)
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		return server, client
	}

	server1, client1 := connect(first)
	defer client1.Close()
	defer server1.Close()
	server2, client2 := connect(second)
	defer client2.Close()
	defer server2.Close()
	if peerCalls.Load() != 2 {
		t.Fatalf("peer binding calls = %d, want 2", peerCalls.Load())
	}

	open1 := streamOpenForIdentity(first, "route-a", "multi-first")
	stream1, err := server1.OpenStream(ctx, open1)
	if err != nil {
		t.Fatalf("open first identity stream: %v", err)
	}
	connector1, metadata1, err := client1.AcceptStream(ctx)
	if err != nil {
		t.Fatalf("accept first identity stream: %v", err)
	}
	if metadata1 != open1 {
		t.Fatalf("first metadata = %+v, want %+v", metadata1, open1)
	}
	_ = stream1.Close()
	_ = connector1.Close()

	if _, err := server1.OpenStream(ctx, streamOpenForIdentity(second, "route-a", "cross-identity")); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("cross-identity open error = %v, want identity mismatch", err)
	}

	open2 := streamOpenForIdentity(second, "route-a", "multi-second")
	stream2, err := server2.OpenStream(ctx, open2)
	if err != nil {
		t.Fatalf("open second identity stream: %v", err)
	}
	connector2, metadata2, err := client2.AcceptStream(ctx)
	if err != nil {
		t.Fatalf("accept second identity stream: %v", err)
	}
	if metadata2 != open2 {
		t.Fatalf("second metadata = %+v, want %+v", metadata2, open2)
	}
	_ = stream2.Close()
	_ = connector2.Close()

	if err := server1.Close(); err != nil {
		t.Fatalf("close first identity: %v", err)
	}
	open2.RequestID = "multi-second-after-first-close"
	stream2, err = server2.OpenStream(ctx, open2)
	if err != nil {
		t.Fatalf("second identity after first close: %v", err)
	}
	connector2, _, err = client2.AcceptStream(ctx)
	if err != nil {
		t.Fatalf("accept second identity after first close: %v", err)
	}
	_ = stream2.Close()
	_ = connector2.Close()
}

func TestTCPMuxListenerRejectsMissingOrWrongALPN(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	identity := testCarrierIdentity()
	config := testCarrierConfig(2)
	service, err := NewHTTPService(ctx, ServiceConfig{Carrier: config, TCP: &EndpointConfig{Address: "127.0.0.1:0", TLS: serverTLS, PeerBinding: func(tls.ConnectionState) (Identity, error) { return identity, nil }}})
	if err != nil {
		t.Fatalf("listen TCP: %v", err)
	}
	defer service.Close()
	for _, tc := range []struct {
		name   string
		protos []string
	}{
		{name: "missing", protos: nil},
		{name: "wrong", protos: []string{"wrong.protocol"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A raw TLS dial, not an HTTP transport: net/http's forced-HTTP2
			// transport rewrites NextProtos to ["h2"], which would hide the
			// very ALPN this test withholds.
			tlsConfig := clientTLS.Clone()
			tlsConfig.NextProtos = tc.protos
			connection, err := (&tls.Dialer{Config: tlsConfig}).DialContext(ctx, "tcp", service.TCPAddr().String())
			if err == nil {
				state := connection.(*tls.Conn).ConnectionState()
				if state.NegotiatedProtocol == "h2" {
					_ = connection.Close()
					t.Fatal("invalid ALPN unexpectedly negotiated carrier protocol")
				}
				_ = connection.Close()
			}
			acceptCtx, acceptCancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer acceptCancel()
			if _, err := service.Accept(acceptCtx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("invalid ALPN accept error = %v, want deadline (no carrier accepted)", err)
			}
		})
	}
}
