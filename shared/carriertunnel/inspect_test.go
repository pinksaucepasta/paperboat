package carriertunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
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
	"sync"
	"testing"
	"time"
)

const innerName = "carrier.example.test"

// testCert issues a certificate for name, signed by parent (self-signed when parent is nil).
func testCert(t *testing.T, name string, parent *tls.Certificate) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true, IsCA: parent == nil}
	signer, signerKey := tmpl, any(key)
	if parent != nil {
		signer, signerKey = parent.Leaf, parent.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// inspector is a TLS-inspecting company proxy: it answers CONNECT, re-signs the outer TLS with its own CA (which the
// machine trusts, as a company CA is), opens its own TLS to the real server and reads every plaintext byte between.
// tamper, when set, changes the client's bytes after the HTTP upgrade request.
type inspector struct {
	proxy      *http.Server
	url        *url.URL
	roots      *x509.CertPool // the company CA, in the machine's roots
	mu         sync.Mutex
	seen       bytes.Buffer // every plaintext byte the inspector saw, both directions
	clientCert bool         // the outer leg presented a client certificate
}

func newInspector(t *testing.T, upstream string, upstreamRoots *x509.CertPool, tamper bool) *inspector {
	t.Helper()
	ca := testCert(t, "Company Inspection CA", nil)
	leaf := testCert(t, testHost, &ca)
	in := &inspector{roots: x509.NewCertPool()}
	in.roots.AddCert(ca.Leaf)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	in.url = &url.URL{Scheme: "http", Host: listener.Addr().String()}
	in.proxy = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "proxy", http.StatusForbidden)
			return
		}
		host, _, _ := net.SplitHostPort(r.Host)
		raw, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer raw.Close()
		// Answered only after the hijack: before it, the server's background read can take the first byte of the client's hello.
		if _, err := raw.Write([]byte("HTTP/1.1 200 OK\r\n\r\n")); err != nil {
			return
		}
		client := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{leaf}, ClientAuth: tls.RequestClientCert, NextProtos: []string{"http/1.1"}})
		if client.Handshake() != nil {
			return
		}
		in.mu.Lock()
		in.clientCert = len(client.ConnectionState().PeerCertificates) > 0
		in.mu.Unlock()
		server, err := tls.Dial("tcp", upstream, &tls.Config{RootCAs: upstreamRoots, ServerName: host, NextProtos: []string{"http/1.1"}})
		if err != nil {
			return
		}
		defer server.Close()
		done := make(chan struct{}, 2)
		go func() { in.copy(server, client, tamper); done <- struct{}{} }()
		go func() { in.copy(client, server, false); done <- struct{}{} }()
		<-done
	})}
	go func() { _ = in.proxy.Serve(listener) }()
	t.Cleanup(func() { _ = in.proxy.Close() })
	return in
}

// copy moves src to dst, recording the plaintext; with tamper, every chunk after the first (the upgrade request)
// has its last byte flipped.
func (in *inspector) copy(dst, src net.Conn, tamper bool) {
	defer dst.Close()
	buf := make([]byte, 32<<10)
	for first := true; ; first = false {
		n, err := src.Read(buf)
		if n > 0 {
			in.mu.Lock()
			in.seen.Write(buf[:n])
			in.mu.Unlock()
			if tamper && !first {
				buf[n-1] ^= 0xff
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (in *inspector) saw() (string, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.seen.String(), in.clientCert
}

// pinnedCarrier is the inner end: today's carrier TLS (TLS 1.3, a self-signed server certificate the machine pins,
// a required client certificate) answering one line. It reports the client certificate it saw, or its error.
type pinnedCarrier struct {
	cert   tls.Certificate
	result chan error
	peer   chan []byte
}

func newPinnedCarrier(t *testing.T) *pinnedCarrier {
	return &pinnedCarrier{cert: testCert(t, innerName, nil), result: make(chan error, 1), peer: make(chan []byte, 1)}
}

func (p *pinnedCarrier) serve(_ context.Context, conn net.Conn) {
	server := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{p.cert}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
	defer server.Close()
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))
	if err := server.Handshake(); err != nil {
		p.result <- err
		return
	}
	p.peer <- server.ConnectionState().PeerCertificates[0].Raw
	line, err := bufio.NewReader(server).ReadString('\n')
	if err == nil {
		_, err = server.Write([]byte("carrier:" + line))
	}
	p.result <- err
}

// machineTLS is the machine's pinned inner config: it trusts the carrier's own certificate and nothing else.
func (p *pinnedCarrier) machineTLS(client tls.Certificate) *tls.Config {
	pin := x509.NewCertPool()
	pin.AddCert(p.cert.Leaf)
	return &tls.Config{RootCAs: pin, ServerName: innerName, Certificates: []tls.Certificate{client}, MinVersion: tls.VersionTLS13}
}

// Behind a TLS-inspecting proxy the outer leg verifies under the company CA and carries no identity, while the
// inner pinned mutual TLS completes end to end: the inspector sees the tunnel request but none of the inner bytes.
func TestTunnelThroughInspectingProxyKeepsInnerPinnedTLS(t *testing.T) {
	carrier := newPinnedCarrier(t)
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: carrier.serve}})
	in := newInspector(t, f.server.Listener.Addr().String(), f.roots, false)
	machine := testCert(t, "machine", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, _ := URL(testHost, TargetEdge)
	// The caller's identity in the outer config must never be sent.
	outer, err := Dial(ctx, DialConfig{URL: u, Proxy: http.ProxyURL(in.url), TLS: &tls.Config{RootCAs: in.roots, Certificates: []tls.Certificate{machine}}})
	if err != nil {
		t.Fatalf("outer dial through the inspector: %v", err)
	}
	defer outer.Close()
	inner := tls.Client(outer, carrier.machineTLS(machine))
	_ = inner.SetDeadline(time.Now().Add(5 * time.Second))
	const secret = "grant-and-tunnel-bytes-7f3a"
	if _, err := inner.Write([]byte(secret + "\n")); err != nil {
		t.Fatalf("inner pinned handshake through the inspector: %v", err)
	}
	reply, err := bufio.NewReader(inner).ReadString('\n')
	if err != nil || reply != "carrier:"+secret+"\n" {
		t.Fatalf("inner reply %q, %v", reply, err)
	}
	if got := <-carrier.peer; !bytes.Equal(got, machine.Leaf.Raw) {
		t.Fatal("the carrier did not see the machine's certificate")
	}
	inner.Close()
	if err := <-carrier.result; err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("carrier: %v", err)
	}
	seen, clientCert := in.saw()
	if !strings.Contains(seen, "GET "+Path+"?to=edge") {
		t.Fatal("the inspector did not see the tunnel request: it was not inspecting")
	}
	if strings.Contains(seen, secret) || strings.Contains(seen, innerName) {
		t.Fatal("the inspector saw inner bytes in plaintext")
	}
	if clientCert {
		t.Fatal("the outer leg presented a client certificate")
	}
}

// An inspector that changes the inner bytes breaks the inner pinned handshake: it fails closed, never completing.
func TestTunnelInnerTLSFailsClosedWhenInspectorRewrites(t *testing.T) {
	carrier := newPinnedCarrier(t)
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: carrier.serve}})
	in := newInspector(t, f.server.Listener.Addr().String(), f.roots, true)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, _ := URL(testHost, TargetEdge)
	outer, err := Dial(ctx, DialConfig{URL: u, Proxy: http.ProxyURL(in.url), TLS: &tls.Config{RootCAs: in.roots}})
	if err != nil {
		t.Fatalf("outer dial: %v", err)
	}
	defer outer.Close()
	inner := tls.Client(outer, carrier.machineTLS(testCert(t, "machine", nil)))
	_ = inner.SetDeadline(time.Now().Add(5 * time.Second))
	if err := inner.Handshake(); err == nil {
		t.Fatal("inner handshake completed over rewritten bytes")
	}
	select {
	case <-carrier.peer:
		t.Fatal("the carrier admitted a handshake over rewritten bytes")
	case err := <-carrier.result:
		if err == nil {
			t.Fatal("the carrier reported success over rewritten bytes")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("the carrier neither failed nor finished")
	}
}

// The same inspector in front of a direct pinned dial (no tunnel) is refused by the pin: inspection is only ever
// passed by tunnelling, never by trusting what the system roots trust.
func TestDirectPinnedDialFailsThroughInspector(t *testing.T) {
	carrier := newPinnedCarrier(t)
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: carrier.serve}})
	in := newInspector(t, f.server.Listener.Addr().String(), f.roots, false)
	raw, err := net.Dial("tcp", in.url.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := raw.Write([]byte("CONNECT " + testHost + ":443 HTTP/1.1\r\nHost: " + testHost + ":443\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(raw), nil)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v", err)
	}
	config := carrier.machineTLS(testCert(t, "machine", nil))
	config.ServerName = testHost
	var unknown x509.UnknownAuthorityError
	if err := tls.Client(raw, config).Handshake(); !errors.As(err, &unknown) {
		t.Fatalf("pinned dial through the inspector: %v, want an unknown-authority refusal", err)
	}
}
