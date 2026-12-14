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
	"io"
	"math/big"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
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

// The QUIC liveness values the HTTP/3 carrier dials with: a keepalive every 5 s and close after
// 30 s without a packet from the edge, matched by the edge's own QUIC config since the lower
// idle of the two peers applies (audit T6).
func TestDataCarrierQUICLivenessDefaults(t *testing.T) {
	if quicMaxIdleTimeout != 30*time.Second || quicKeepAlivePeriod != 5*time.Second {
		t.Fatalf("QUIC liveness keepalive %s idle %s, want 5 s and 30 s", quicKeepAlivePeriod, quicMaxIdleTimeout)
	}
	config := defaultQUICConfig()
	if config.MaxIdleTimeout != 30*time.Second || config.KeepAlivePeriod != 5*time.Second {
		t.Fatalf("QUIC config idle %s keepalive %s, want 30 s and 5 s", config.MaxIdleTimeout, config.KeepAlivePeriod)
	}
}

// F21-168: the QUIC config's incoming-stream credit must cover the carrier's configured
// concurrent streams, or stream N+1 waits for an earlier stream to close.
func TestDefaultQUICConfigCoversCarrierStreamCount(t *testing.T) {
	config := DefaultDataCarrierConfig()
	if credit := defaultQUICConfig().MaxIncomingStreams; credit < int64(config.MaximumStreams+config.QueueDepth+1) {
		t.Fatalf("QUIC incoming-stream credit %d is below the carrier stream count %d", credit, config.MaximumStreams+config.QueueDepth+1)
	}
}
