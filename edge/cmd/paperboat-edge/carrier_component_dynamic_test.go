package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// h2OnlyTransport speaks HTTP/2 only, so a carrier CONNECT is never downgraded to HTTP/1.
func h2OnlyTransport(config *tls.Config) *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	return &http.Transport{TLSClientConfig: config, Protocols: protocols}
}

func dynamicCarrierCertificate(t *testing.T, commonName string, public ed25519.PublicKey, private ed25519.PrivateKey) tls.Certificate {
	t.Helper()
	if public == nil || private == nil {
		var err error
		public, private, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
	}
	return dynamicCarrierCertificateWithTemplate(t, commonName, public, private, nil)
}

func dynamicCarrierCertificateWithURI(t *testing.T, commonName string, public ed25519.PublicKey, private ed25519.PrivateKey, identity datacarrier.Identity, edgeProcess string) (tls.Certificate, error) {
	uri, err := connectorprotocol.CarrierIdentityURN(connectorprotocol.CarrierIdentityBinding{
		AccountID: identity.AccountID, HostID: identity.HostID, TunnelID: identity.TunnelID,
		ConnectorID: identity.ConnectorID, SessionID: identity.SessionID,
		ProcessGeneration: identity.ProcessGeneration, ConfigGeneration: identity.Generation,
		EdgeProcessEpoch: edgeProcess,
	})
	if err != nil {
		return tls.Certificate{}, err
	}
	return dynamicCarrierCertificateWithTemplate(t, commonName, public, private, uri), nil
}

func dynamicCarrierCertificateWithTemplate(t *testing.T, commonName string, public ed25519.PublicKey, private ed25519.PrivateKey, uri *url.URL) tls.Certificate {
	t.Helper()
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: commonName},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	if uri != nil {
		template.URIs = []*url.URL{uri}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}
}

func dynamicCarrierListenAddresses(t *testing.T) (string, string) {
	t.Helper()
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpAddress := tcp.Addr().String()
	_ = tcp.Close()
	quic, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	quicAddress := quic.LocalAddr().String()
	_ = quic.Close()
	return tcpAddress, quicAddress
}

func waitDynamicCondition(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("condition did not become true: %v", ctx.Err())
		}
	}
}

type dynamicHTTPLink struct {
	io.ReadCloser
	writer *io.PipeWriter
}

func (l dynamicHTTPLink) Write(p []byte) (int, error) { return l.writer.Write(p) }
func (l dynamicHTTPLink) Close() error                { _ = l.writer.Close(); return l.ReadCloser.Close() }

// newTestProcessCarrierServerTrust mints one in-memory leaf/key for one edge
// process, as the deleted production constructor did. Tests use it only as
// scaffolding: the pin and chain an admission or a deployment file binds.
func newTestProcessCarrierServerTrust(nodeID, processEpoch, hostname string, now time.Time, lifetime time.Duration) (control.ProcessCarrierServerTrust, error) {
	if strings.TrimSpace(nodeID) == "" || strings.TrimSpace(processEpoch) == "" || strings.TrimSpace(hostname) != hostname || hostname == "" || lifetime <= 0 || lifetime > control.MaxProcessCarrierServerCertificateLifetime {
		return control.ProcessCarrierServerTrust{}, errors.New("invalid process carrier server trust request")
	}
	if ip := net.ParseIP(hostname); ip == nil && (len(hostname) > 253 || strings.ContainsAny(hostname, "/:@\r\n\x00")) {
		return control.ProcessCarrierServerTrust{}, errors.New("invalid process carrier server hostname")
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Paperboat edge carrier " + nodeID},
		NotBefore: now.UTC().Add(-time.Minute), NotAfter: now.UTC().Add(lifetime),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(hostname); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{hostname}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	certificate := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: privateKey}
	pin, err := control.CarrierServerSPKISHA256(certificate)
	if err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	chain, err := control.CarrierServerCertificateChainPEM(certificate)
	if err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	if err := control.ValidateCarrierServerCertificateChain(chain, pin, hostname, now.UTC()); err != nil {
		return control.ProcessCarrierServerTrust{}, err
	}
	return control.ProcessCarrierServerTrust{Certificate: certificate, SPKISHA256: pin, CertificateChainPEM: chain}, nil
}

// testCarrierConn adapts a ReadWriteCloser link to the net.Conn yamux needs.
type testCarrierConn struct{ io.ReadWriteCloser }

func (c testCarrierConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.ParseIP("127.0.0.1")} }
func (c testCarrierConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("127.0.0.1")} }
func (c testCarrierConn) SetDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return v.SetDeadline(t)
	}
	return nil
}
func (c testCarrierConn) SetReadDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return v.SetReadDeadline(t)
	}
	return nil
}
func (c testCarrierConn) SetWriteDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return v.SetWriteDeadline(t)
	}
	return nil
}

// testCarrierClient is a test-only host peer for the edge's carrier
// component: the production host client lives in the CLI connector, so these
// tests speak the peer side of the wire protocol over a plain yamux client
// session and read the stream preface the edge writes.
type testCarrierClient struct{ session *yamux.Session }

func newTestCarrierClient(link io.ReadWriteCloser) (*testCarrierClient, error) {
	config := yamux.DefaultConfig()
	config.LogOutput = io.Discard
	config.EnableKeepAlive = true
	session, err := yamux.Client(testCarrierConn{ReadWriteCloser: link}, config, nil)
	if err != nil {
		return nil, err
	}
	return &testCarrierClient{session: session}, nil
}

func (c *testCarrierClient) AcceptStream(ctx context.Context) (io.ReadWriteCloser, datacarrier.StreamOpen, error) {
	type accepted struct {
		stream *yamux.Stream
		err    error
	}
	results := make(chan accepted, 1)
	go func() {
		stream, err := c.session.AcceptStream()
		results <- accepted{stream: stream, err: err}
	}()
	var stream *yamux.Stream
	select {
	case <-ctx.Done():
		return nil, datacarrier.StreamOpen{}, ctx.Err()
	case result := <-results:
		if result.err != nil {
			return nil, datacarrier.StreamOpen{}, result.err
		}
		stream = result.stream
	}
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	open, err := connectorprotocol.ReadStreamOpen(stream)
	_ = stream.SetReadDeadline(time.Time{})
	if err != nil {
		_ = stream.Close()
		return nil, datacarrier.StreamOpen{}, err
	}
	return stream, datacarrier.StreamOpen(open), nil
}

func (c *testCarrierClient) Ping(ctx context.Context) error {
	results := make(chan error, 1)
	go func() {
		_, err := c.session.Ping()
		results <- err
	}()
	select {
	case err := <-results:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *testCarrierClient) Close() error { return c.session.Close() }
