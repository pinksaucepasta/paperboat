package connector

import (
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
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
)

// A pinned handshake that meets a company CA's re-signed certificate is reported as TLS inspection only when that
// chain verifies under the roots the machine trusts; the pin itself still refuses it.
func TestNoteTLSInspectionNeedsAChainTheMachineTrusts(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "company inspection CA"}, DNSNames: []string{"edge.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0") // a socket, not net.Pipe: the client's alert must not wait on the server's flight
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		server, err := listener.Accept()
		if err != nil {
			return
		}
		defer server.Close()
		_ = server.SetDeadline(time.Now().Add(10 * time.Second))
		_ = tls.Server(server, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}).Handshake()
	}()
	client, err := net.DialTimeout("tcp", listener.Addr().String(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	pinned := x509.NewCertPool() // the edge's own chain: not the inspector's
	handshakeErr := tls.Client(client, &tls.Config{ServerName: "edge.example.test", RootCAs: pinned, MinVersion: tls.VersionTLS13}).Handshake()
	if handshakeErr == nil {
		t.Fatal("the pinned handshake accepted the inspector's certificate")
	}
	failure := &HTTPCarrierFailure{Stage: "round_trip", Cause: errors.Join(ErrDataCarrierTLS, handshakeErr)}
	companyRoots := x509.NewCertPool()
	companyRoots.AddCert(inspector)
	if !noteTLSInspection(failure, "edge.example.test", "", companyRoots) {
		t.Fatal("a chain the machine trusts was not reported as inspection")
	}
	if noteTLSInspection(failure, "other.example.test", "", companyRoots) {
		t.Fatal("a chain for another name was reported as inspection")
	}
	if noteTLSInspection(failure, "edge.example.test", "", x509.NewCertPool()) {
		t.Fatal("an untrusted chain was reported as inspection")
	}
	if noteTLSInspection(&HTTPCarrierFailure{Stage: "round_trip", Cause: errors.New("connection refused")}, "edge.example.test", "", companyRoots) {
		t.Fatal("a failure without a certificate was reported as inspection")
	}
}

const tunnelFixtureHost = "edge-t.example.test"

// tunnelFixture is a company network around one edge: a direct carrier address (whatever the case puts there), and
// the edge's HTTPS carrier tunnel reached only through a CONNECT proxy, whose tunneled bytes reach carrierTLS.
type tunnelFixture struct {
	config   NetworkDialerConfig
	identity DataCarrierIdentity
	connects atomic.Int32 // CONNECTs the proxy answered: tunnel dials
	refuse   atomic.Bool  // the proxy refuses (a tunnel that stopped working)
}

func newTunnelFixture(t *testing.T, direct string, carrierTLS *tls.Config, clientTLS *tls.Config, binding DataCarrierPeerBinding) *tunnelFixture {
	t.Helper()
	f := &tunnelFixture{identity: testDataCarrierIdentity()}
	tunneled := make(chan net.Conn)
	done := make(chan struct{}) // closed by the carrier server's Close (chanListener.Close), which releases its Accept
	carrierTLS = carrierTLS.Clone()
	carrierTLS.NextProtos = []string{"h2"}
	carrier := &http.Server{Handler: tunnelEchoHandler(0), TLSConfig: carrierTLS}
	go carrier.Serve(tls.NewListener(&chanListener{conns: tunneled, done: done}, carrierTLS))
	t.Cleanup(func() { _ = carrier.Close() })
	handler, err := carriertunnel.NewHandler(carriertunnel.HandlerConfig{Host: tunnelFixtureHost, MaxPerAddress: 16, MaxTotal: 16,
		Targets: map[carriertunnel.Target]func(context.Context, net.Conn){carriertunnel.TargetEdge: func(ctx context.Context, conn net.Conn) {
			closed := &tunnelClosedConn{Conn: conn, closed: make(chan struct{})}
			select {
			case tunneled <- closed:
			case <-ctx.Done():
				return
			case <-done:
				return
			}
			select {
			case <-closed.closed:
			case <-ctx.Done():
			}
		}}})
	if err != nil {
		t.Fatal(err)
	}
	ingressCertificate := selfSignedTunnelCertificate(t, tunnelFixtureHost)
	ingress := httptest.NewUnstartedServer(handler)
	ingress.TLS = &tls.Config{Certificates: []tls.Certificate{ingressCertificate}}
	ingress.StartTLS()
	t.Cleanup(ingress.Close)
	roots := x509.NewCertPool()
	roots.AddCert(ingressCertificate.Leaf)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != tunnelFixtureHost+":443" || f.refuse.Load() {
			http.Error(w, "proxy refused", http.StatusForbidden)
			return
		}
		f.connects.Add(1)
		upstream, err := net.Dial("tcp", ingress.Listener.Addr().String())
		if err != nil {
			http.Error(w, "upstream", http.StatusBadGateway)
			return
		}
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}))
	t.Cleanup(proxy.Close)
	proxyURL, _ := url.Parse(proxy.URL)
	endpoint := DataCarrierEndpointConfig{Address: direct, TLS: clientTLS, ExpectedIdentity: f.identity, PeerBinding: binding}
	f.config = NetworkDialerConfig{TCPMux: endpoint, Tunnel: carriertunnel.DialConfig{URL: "wss://" + tunnelFixtureHost + carriertunnel.Path + "?to=edge",
		Proxy: http.ProxyURL(proxyURL), TLS: &tls.Config{RootCAs: roots}}}
	return f
}

func (f *tunnelFixture) dial(t *testing.T, dialer DataCarrierDialer) (DataCarrierDialResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	result, err := dialer(ctx, DataCarrierDialRequest{Transport: HTTP2, Identity: f.identity})
	if err == nil {
		t.Cleanup(func() { _ = result.Link.Close() })
		if _, werr := result.Link.Write([]byte{'t'}); werr != nil {
			t.Fatalf("write: %v", werr)
		}
		got := make([]byte, 1)
		if _, rerr := io.ReadFull(result.Link, got); rerr != nil || got[0] != 't' {
			t.Fatalf("echo = %q, %v", got, rerr)
		}
	}
	return result, err
}

func tunnelPeerBinding(identity DataCarrierIdentity) DataCarrierPeerBinding {
	return func(state tls.ConnectionState) (DataCarrierIdentity, error) {
		if len(state.VerifiedChains) == 0 {
			return DataCarrierIdentity{}, errors.New("unverified peer")
		}
		return identity, nil
	}
}

// tunnelEchoHandler is the edge's CONNECT carrier: status (0 = 200) then echo.
func tunnelEchoHandler(status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		buffer := make([]byte, 1)
		for {
			n, err := r.Body.Read(buffer)
			if n > 0 {
				_, _ = w.Write(buffer[:n])
				w.(http.Flusher).Flush()
			}
			if err != nil {
				return
			}
		}
	})
}

// countingListener counts the direct connections the carrier address received.
type countingListener struct {
	net.Listener
	accepted atomic.Int32
}

func (l *countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted.Add(1)
	}
	return conn, err
}

// directCarrier serves the carrier handler at a direct address with serverTLS (the real edge, or an inspector).
func directCarrier(t *testing.T, serverTLS *tls.Config, handler http.Handler) *countingListener {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &countingListener{Listener: raw}
	serverTLS = serverTLS.Clone()
	serverTLS.NextProtos = []string{"h2"}
	server := &http.Server{Handler: handler, TLSConfig: serverTLS}
	go server.Serve(tls.NewListener(listener, serverTLS))
	t.Cleanup(func() { _ = server.Close() })
	return listener
}

func TestHTTP2FallsBackToTheCarrierTunnelOnlyWhenTheDirectPathFails(t *testing.T) {
	clientTLS, serverTLS, _ := testDataCarrierCertificates(t)
	_, otherTLS, _ := testDataCarrierCertificates(t) // another CA: an inspector, or the wrong edge
	identity := testDataCarrierIdentity()
	refused := func(t *testing.T) string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		_ = listener.Close()
		return address
	}
	t.Run("refused direct path, tunnel reaches the pinned edge", func(t *testing.T) {
		f := newTunnelFixture(t, refused(t), serverTLS, clientTLS, tunnelPeerBinding(identity))
		if _, err := f.dial(t, NewHTTPNetworkDialer(f.config)); err != nil || f.connects.Load() != 1 {
			t.Fatalf("dial = %v, tunnel dials %d", err, f.connects.Load())
		}
	})
	t.Run("refused direct path, tunnel to an edge the pin refuses", func(t *testing.T) {
		f := newTunnelFixture(t, refused(t), otherTLS, clientTLS, tunnelPeerBinding(identity))
		if _, err := f.dial(t, NewHTTPNetworkDialer(f.config)); !errors.Is(err, ErrDataCarrierTLS) || f.connects.Load() != 1 {
			t.Fatalf("an unpinned edge through the tunnel = %v (tunnel dials %d)", err, f.connects.Load())
		}
	})
	t.Run("silently dropped direct path, tunnel after 2 s", func(t *testing.T) {
		dropped, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers the handshake
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var held []net.Conn
		t.Cleanup(func() {
			_ = dropped.Close()
			mu.Lock()
			defer mu.Unlock()
			for _, conn := range held {
				_ = conn.Close()
			}
		})
		go func() {
			for {
				conn, err := dropped.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				held = append(held, conn)
				mu.Unlock()
			}
		}()
		f := newTunnelFixture(t, dropped.Addr().String(), serverTLS, clientTLS, tunnelPeerBinding(identity))
		start := time.Now()
		_, err = f.dial(t, NewHTTPNetworkDialer(f.config))
		if elapsed := time.Since(start); err != nil || f.connects.Load() != 1 || elapsed < tunnelDirectTimeout || elapsed > tunnelDirectTimeout+3*time.Second {
			t.Fatalf("dial = %v after %v, tunnel dials %d", err, elapsed, f.connects.Load())
		}
	})
	for _, c := range []struct {
		name    string
		status  int
		binding DataCarrierPeerBinding
	}{
		{name: "edge refuses the CONNECT", status: http.StatusForbidden, binding: tunnelPeerBinding(identity)},
		{name: "edge identity binding fails", binding: func(tls.ConnectionState) (DataCarrierIdentity, error) {
			return DataCarrierIdentity{}, errors.New("not this edge")
		}},
	} {
		t.Run(c.name+": no tunnel", func(t *testing.T) {
			direct := directCarrier(t, serverTLS, tunnelEchoHandler(c.status))
			f := newTunnelFixture(t, direct.Addr().String(), serverTLS, clientTLS, c.binding)
			_, err := f.dial(t, NewHTTPNetworkDialer(f.config))
			if err == nil || f.connects.Load() != 0 || direct.accepted.Load() != 1 {
				t.Fatalf("dial = %v, tunnel dials %d, direct %d: the edge answered, so the tunnel must not be tried", err, f.connects.Load(), direct.accepted.Load())
			}
		})
	}
	t.Run("tunnel first while it works, direct again after it fails", func(t *testing.T) {
		inspected := directCarrier(t, otherTLS, tunnelEchoHandler(0))
		f := newTunnelFixture(t, inspected.Addr().String(), serverTLS, clientTLS, tunnelPeerBinding(identity))
		dialer := NewHTTPNetworkDialer(f.config)
		if _, err := f.dial(t, dialer); err != nil || f.connects.Load() != 1 || inspected.accepted.Load() != 1 {
			t.Fatalf("first dial = %v, tunnel %d, direct %d", err, f.connects.Load(), inspected.accepted.Load())
		}
		if _, err := f.dial(t, dialer); err != nil || f.connects.Load() != 2 || inspected.accepted.Load() != 1 {
			t.Fatalf("second dial must skip the direct path: %v, tunnel %d, direct %d", err, f.connects.Load(), inspected.accepted.Load())
		}
		f.refuse.Store(true)
		if _, err := f.dial(t, dialer); err == nil || inspected.accepted.Load() != 1 {
			t.Fatalf("failed tunnel = %v, direct %d", err, inspected.accepted.Load())
		}
		if _, err := f.dial(t, dialer); err == nil || inspected.accepted.Load() != 2 {
			t.Fatalf("after a failed tunnel the direct path is tried first again: %v, direct %d", err, inspected.accepted.Load())
		}
	})
}

type chanListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *chanListener) Close() error { l.once.Do(func() { close(l.done) }); return nil }
func (*chanListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

type tunnelClosedConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *tunnelClosedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func selfSignedTunnelCertificate(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}
