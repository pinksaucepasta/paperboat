package derpquic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/nodetls"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"tailscale.com/types/key"
)

const tunnelHost = "relay-a.runtime.example.test"

// tunnelRelay is a relay as paperboat-relay runs it next to an edge: the WSS service behind the loopback tunnel
// listener, and an edge's outer tunnel endpoint (fake, from shared/carriertunnel) that splices to=relay to it.
type tunnelRelay struct {
	url      string                                // the signed tunnel URL
	proxy    func(*http.Request) (*url.URL, error) // CONNECT proxy that sends every tunnel to the fake edge
	roots    *x509.CertPool                        // trust for the edge's public certificate
	outer    chan string                           // the outer socket's peer, as the edge saw it
	relaySaw chan string                           // the request's RemoteAddr, as the relay's WSS handler saw it
	tunnels  atomic.Int64                          // outer tunnels the client opened
	refused  atomic.Int64                          // CONNECTs to anything but the tunnel host's 443
}

func (f *fixture) tunnelRelay(server *Server) *tunnelRelay {
	t := f.t
	tr := &tunnelRelay{outer: make(chan string, 8), relaySaw: make(chan string, 8)}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	inner := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tr.relaySaw <- r.RemoteAddr
		server.WSSHandler().ServeHTTP(w, r)
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = inner.Serve(tls.NewListener(NewTunnelListener(ln), WSSServerTLS(f.tls.Certificates[0]))) }()
	t.Cleanup(func() { _ = inner.Close() })

	handler, err := carriertunnel.NewHandler(carriertunnel.HandlerConfig{Host: tunnelHost, Targets: map[carriertunnel.Target]func(context.Context, net.Conn){
		carriertunnel.TargetRelay: func(ctx context.Context, conn net.Conn) {
			tr.outer <- conn.RemoteAddr().String()
			client, err := netip.ParseAddrPort(conn.RemoteAddr().String())
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				return
			}
			defer up.Close()
			if carriertunnel.WritePreamble(up, client) != nil {
				return
			}
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
			go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
			select {
			case <-done:
			case <-ctx.Done():
			}
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	edgeCert := certificateFor(t, tunnelHost)
	tr.roots = x509.NewCertPool()
	tr.roots.AddCert(edgeCert.Leaf)
	edge := httptest.NewUnstartedServer(handler)
	edge.TLS = &tls.Config{Certificates: []tls.Certificate{edgeCert}}
	edge.StartTLS()
	t.Cleanup(edge.Close)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != tunnelHost+":443" {
			tr.refused.Add(1)
			http.Error(w, "CONNECT to the tunnel host only", http.StatusForbidden)
			return
		}
		upstream, err := net.DialTimeout("tcp", edge.Listener.Addr().String(), time.Second)
		if err != nil {
			http.Error(w, "unreachable", http.StatusBadGateway)
			return
		}
		client, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		tr.tunnels.Add(1)
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(client, upstream); _ = client.Close() }()
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	tr.proxy = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	if tr.url, err = carriertunnel.URL(tunnelHost, carriertunnel.TargetRelay); err != nil {
		t.Fatal(err)
	}
	return tr
}

func (tr *tunnelRelay) dial(ctx context.Context) (net.Conn, error) {
	return carriertunnel.Dial(ctx, carriertunnel.DialConfig{URL: tr.url, Proxy: tr.proxy, TLS: &tls.Config{RootCAs: tr.roots}})
}

// refusingDirect is the relay's direct WSS port on a network that resets it (a firewall allowing only the proxy).
func refusingDirect(t *testing.T) (address string, attempts *atomic.Int64) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	attempts = new(atomic.Int64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			attempts.Add(1)
			_ = c.Close()
		}
	}()
	return ln.Addr().String(), attempts
}

func pinnedRelayTLS(t *testing.T, f *fixture, cert tls.Certificate, mismatch bool) *tls.Config {
	digest := sha256.Sum256(f.tls.Certificates[0].Leaf.RawSubjectPublicKeyInfo)
	if mismatch {
		digest[0] ^= 1
	}
	config, err := nodetls.ClientConfig(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ServerName: "localhost"}, base64.RawURLEncoding.EncodeToString(digest[:]))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// Behind a network that allows only the proxy (UDP and the relay's port blocked), the carrier goes QUIC, then direct
// WSS, then the tunnel; the relay admits it with today's grant and pinned client certificate, sees the real client's
// address, and forwards packets both ways.
func TestCarrierTunnelAfterQUICAndDirectWSS(t *testing.T) {
	f := newFixture(t)
	server, quicAddress, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	a := f.client(quicAddress, ca, ga)
	connect(t, a)

	reserved, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	blockedUDP := reserved.LocalAddr().String()
	_ = reserved.Close()
	direct, directAttempts := refusingDirect(t)
	credential := func(context.Context) (string, error) { return f.token(gb), nil }
	quic := NewClient(ClientConfig{Address: blockedUDP, TLS: pinnedRelayTLS(t, f, cb, false), Credential: credential})
	wss := NewWSSClient(WSSClientConfig{URL: "wss://localhost:443/derp", DialAddress: direct, TLS: pinnedRelayTLS(t, f, cb, false), Credential: credential, Tunnel: tr.dial})
	b := NewFallbackCarrier(quic, wss, time.Hour)
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	if err := b.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if active, _ := b.current(); active != wss || directAttempts.Load() == 0 || tr.tunnels.Load() != 1 {
		t.Fatalf("carrier order: wss active %v, direct attempts %d, tunnels %d", active == wss, directAttempts.Load(), tr.tunnels.Load())
	}
	if outer, saw := <-tr.outer, <-tr.relaySaw; saw != outer {
		t.Fatalf("relay saw %s, the edge's outer peer was %s", saw, outer)
	}
	payload := bytes.Repeat([]byte{0x5a}, 1312)
	if err := a.Send(kb, payload); err != nil {
		t.Fatal(err)
	}
	receiveWSS(t, wss, ka, payload)
	if err := b.Send(ka, payload); err != nil {
		t.Fatal(err)
	}
	receive(t, a, kb, payload)
}

// Behind a proxy the relay's own port (7274 on a node whose edge owns 443) is never asked for: a company proxy refuses or
// inspects a CONNECT to it (golden G-59 windows #3 2026-12-17: CONNECT *:7274 in the proxy's log). The WebSocket goes
// through the carrier tunnel on 443 at once, as Tailscale's DERP client CONNECTs only to :443.
func TestProxiedRelayOnItsOwnPortTakesTheTunnelOnly(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	cert := certificate(t)
	g := f.grant(key.NewNode().Public(), cert, "proxied")
	direct, directAttempts := refusingDirect(t)
	// Like the environment proxy (http.ProxyFromEnvironment), it answers only http and https requests.
	proxy := func(r *http.Request) (*url.URL, error) {
		if r.URL.Scheme != "https" && r.URL.Scheme != "http" {
			return nil, nil
		}
		return tr.proxy(r)
	}
	wss := NewWSSClient(WSSClientConfig{URL: "wss://localhost:7274/derp", DialAddress: direct, Proxy: proxy,
		TLS: pinnedRelayTLS(t, f, cert, false), Credential: func(context.Context) (string, error) { return f.token(g), nil }, Tunnel: tr.dial})
	defer wss.Close()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	if err := wss.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if tr.refused.Load() != 0 || directAttempts.Load() != 0 || tr.tunnels.Load() != 1 {
		t.Fatalf("proxied CONNECTs to the relay's port %d, direct attempts %d, tunnels %d", tr.refused.Load(), directAttempts.Load(), tr.tunnels.Load())
	}
}

// A workspace's own relay has no tunnel name: where its own port is blocked it is asked on the node's public port, offering the
// protocol the edge there passes on unopened, with the same pinned TLS.
func TestRelayWithoutATunnelAnswersOnThePublicPort(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	public, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	offered := make(chan []string, 4)
	config := WSSServerTLS(f.tls.Certificates[0])
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		offered <- hello.SupportedProtos
		return nil, nil
	}
	service := &http.Server{Handler: server.WSSHandler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = service.Serve(tls.NewListener(public, config)) }()
	t.Cleanup(func() { _ = service.Close() })
	cert := certificate(t)
	g := f.grant(key.NewNode().Public(), cert, "own")
	direct, directAttempts := refusingDirect(t)
	connect := func(mismatch bool, proxy func(*http.Request) (*url.URL, error)) error {
		wss := NewWSSClient(WSSClientConfig{URL: "wss://localhost:7274/derp", DialAddress: direct, PublicPort: public.Addr().(*net.TCPAddr).Port, Proxy: proxy,
			TLS: pinnedRelayTLS(t, f, cert, mismatch), Credential: func(context.Context) (string, error) { return f.token(g), nil }})
		defer wss.Close()
		ctx, cancel := context.WithTimeout(context.Background(), waitBound)
		defer cancel()
		return wss.Connect(ctx)
	}
	if err := connect(false, nil); err != nil {
		t.Fatal(err)
	}
	if directAttempts.Load() != 1 {
		t.Fatalf("direct attempts %d, want its own port first", directAttempts.Load())
	}
	if protocols := <-offered; len(protocols) != 1 || protocols[0] != nodemesh.RelayWSSALPN {
		t.Fatalf("offered %q", protocols)
	}
	if err := connect(true, nil); !errors.Is(err, nodetls.ErrIdentity) {
		t.Fatalf("a relay with another key on the public port: %v", err)
	}
	<-offered
	attempts := directAttempts.Load()
	via, connects := connectProxy(t)
	if err := connect(false, func(*http.Request) (*url.URL, error) { return via, nil }); err != nil {
		t.Fatal(err)
	}
	if protocols := <-offered; connects.Load() != 1 || directAttempts.Load() != attempts || len(protocols) != 1 || protocols[0] != nodemesh.RelayWSSALPN {
		t.Fatalf("through a proxy: %d CONNECTs, %d direct attempts, offered %q", connects.Load(), directAttempts.Load()-attempts, protocols)
	}
}

// The tunnel carries no trust: a relay identity that does not match the signed pin is refused inside it.
func TestCarrierTunnelKeepsThePin(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	cert := certificate(t)
	g := f.grant(key.NewNode().Public(), cert, "pin")
	direct, _ := refusingDirect(t)
	wss := NewWSSClient(WSSClientConfig{URL: "wss://localhost:443/derp", DialAddress: direct, TLS: pinnedRelayTLS(t, f, cert, true), Credential: func(context.Context) (string, error) { return f.token(g), nil }, Tunnel: tr.dial})
	defer wss.Close()
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	if err := wss.Connect(ctx); !errors.Is(err, nodetls.ErrIdentity) {
		t.Fatalf("mismatched pin through the tunnel: %v", err)
	}
	if tr.tunnels.Load() != 1 || server.Snapshot().Accepted != 0 {
		t.Fatalf("tunnels %d, accepted %d", tr.tunnels.Load(), server.Snapshot().Accepted)
	}
}

// A relay decision on the direct path (here: the relay refuses the grant) is final; the tunnel is not tried.
func TestDirectWSSRefusalSkipsTheTunnel(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	cert := certificate(t)
	g := f.grant(key.NewNode().Public(), cert, "refused")
	g.Issuer = "someone-else"
	wss, _ := f.wss(server, cert, g, nil)
	wss.config.Tunnel = tr.dial
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	if err := wss.Connect(ctx); !errors.Is(err, ErrAdmission) {
		t.Fatalf("refused grant: %v", err)
	}
	if tr.tunnels.Load() != 0 {
		t.Fatalf("a refused grant went on to the tunnel (%d tunnels)", tr.tunnels.Load())
	}
	// A refusal at the upgrade itself (a draining relay answers 503) is a relay decision too.
	g.Issuer = f.verifier.Issuer
	draining, _ := f.wss(server, cert, g, nil)
	draining.config.Tunnel = tr.dial
	server.mu.Lock()
	server.draining = true
	server.mu.Unlock()
	if err := draining.Connect(ctx); err == nil {
		t.Fatal("a draining relay admitted the carrier")
	}
	if tr.tunnels.Load() != 0 {
		t.Fatalf("a draining relay's 503 went on to the tunnel (%d tunnels)", tr.tunnels.Load())
	}
}

// TLS 1.2 would send the client certificate in the clear, readable on the tunnel's outer leg.
func TestWSSRefusesTLS12(t *testing.T) {
	f := newFixture(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", WSSServerTLS(f.tls.Certificates[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); _ = c.Close() }()
		}
	}()
	dial := func(version uint16) error {
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), &tls.Config{RootCAs: f.roots, ServerName: "localhost", MinVersion: version, MaxVersion: version})
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	if err := dial(tls.VersionTLS12); err == nil {
		t.Fatal("the relay's WSS accepted TLS 1.2")
	}
	if err := dial(tls.VersionTLS13); err != nil {
		t.Fatalf("TLS 1.3: %v", err)
	}
}

type pipeListener struct {
	conns chan net.Conn
	once  sync.Once
	done  chan struct{}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

type addressedConn struct {
	net.Conn
	remote net.Addr
}

func (c addressedConn) RemoteAddr() net.Addr { return c.remote }

// The tunnel listener takes only the local edge, and only a connection that names its client first.
func TestTunnelListenerRefusesForeignPeersAndBadPreambles(t *testing.T) {
	inner := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	l := NewTunnelListener(inner)
	defer l.Close()
	client := netip.MustParseAddrPort("198.51.100.7:40000")
	offer := func(remote string, write func(io.Writer)) net.Conn { return offerTunnel(t, inner, remote, write) }
	closed := closedByListener
	good := func(w io.Writer) { _ = carriertunnel.WritePreamble(w, client) }
	if c := offer("192.0.2.1:5000", good); !closed(c) {
		t.Fatal("a non-loopback peer was not closed")
	}
	if c := offer("127.0.0.1:5001", func(w io.Writer) { _, _ = w.Write([]byte("GET / HTTP/1.1\r\n\r\n")) }); !closed(c) {
		t.Fatal("a connection without a preamble was not closed")
	}
	offer("127.0.0.1:5002", good)
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if accepted.RemoteAddr().String() != client.String() {
		t.Fatalf("accepted remote %s, want the preamble's %s", accepted.RemoteAddr(), client)
	}
}

// connectThroughTunnel connects a pinned WSS client whose direct dial goes to direct, and reports the error.
func connectThroughTunnel(t *testing.T, f *fixture, tr *tunnelRelay, direct string) (*WSSClient, error) {
	cert := certificate(t)
	g := f.grant(key.NewNode().Public(), cert, "tunnel")
	wss := NewWSSClient(WSSClientConfig{URL: "wss://localhost:443/derp", DialAddress: direct, TLS: pinnedRelayTLS(t, f, cert, false), Credential: func(context.Context) (string, error) { return f.token(g), nil }, Tunnel: tr.dial})
	t.Cleanup(func() { _ = wss.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), waitBound)
	defer cancel()
	return wss, wss.Connect(ctx)
}

// A company's TLS inspection answers for the relay with a certificate its roots trust: the pin refuses it, the
// inspection is logged, and the carrier goes through the tunnel with the relay's real identity.
func TestInspectedDirectWSSUsesTheTunnelAndLogsIt(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	inspector := certificateFor(t, "localhost")
	inspectionRoots = x509.NewCertPool()
	inspectionRoots.AddCert(inspector.Leaf)
	t.Cleanup(func() { inspectionRoots = nil })
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{inspector}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); _ = c.Close() }()
		}
	}()
	lastInspectionLog.Store(0)
	if _, err := connectThroughTunnel(t, f, tr, ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if tr.tunnels.Load() != 1 || server.Snapshot().Accepted != 1 {
		t.Fatalf("tunnels %d, accepted %d", tr.tunnels.Load(), server.Snapshot().Accepted)
	}
	if lastInspectionLog.Load() == 0 {
		t.Fatal("the inspected direct dial was not logged")
	}
}

// A direct port that swallows packets (no reset, no answer) costs the direct attempt, then the tunnel connects.
func TestSilentDirectWSSUsesTheTunnel(t *testing.T) {
	f := newFixture(t)
	server, _, _ := f.start("127.0.0.1:0")
	tr := f.tunnelRelay(server)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var held sync.WaitGroup
	defer held.Wait()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held.Add(1)
			go func() { defer held.Done(); _, _ = io.Copy(io.Discard, c); _ = c.Close() }()
		}
	}()
	if _, err := connectThroughTunnel(t, f, tr, ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if tr.tunnels.Load() != 1 || server.Snapshot().Accepted != 1 {
		t.Fatalf("tunnels %d, accepted %d", tr.tunnels.Load(), server.Snapshot().Accepted)
	}
}

// offerTunnel hands l a loopback connection whose peer side runs write, and returns that peer side.
func offerTunnel(t *testing.T, inner *pipeListener, remote string, write func(io.Writer)) net.Conn {
	ours, theirs := net.Pipe()
	t.Cleanup(func() { _ = ours.Close() })
	inner.conns <- addressedConn{Conn: theirs, remote: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(remote))}
	go write(ours)
	return ours
}

func closedByListener(c net.Conn) bool {
	_ = c.SetReadDeadline(time.Now().Add(waitBound))
	_, err := c.Read(make([]byte, 1))
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe)
}

// A connection that names no client within the preamble bound, or sends more than a preamble, is closed; one that
// stalls never holds up the next.
func TestTunnelListenerBoundsThePreamble(t *testing.T) {
	inner := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	l := NewTunnelListener(inner)
	defer l.Close()
	silent := func(io.Writer) {}
	started := time.Now()
	stalled := offerTunnel(t, inner, "127.0.0.1:6001", silent)
	client := netip.MustParseAddrPort("203.0.113.9:41000")
	offerTunnel(t, inner, "127.0.0.1:6002", func(w io.Writer) { _ = carriertunnel.WritePreamble(w, client) })
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if accepted.RemoteAddr().String() != client.String() || time.Since(started) >= tunnelPreambleTimeout {
		t.Fatalf("the stalled connection held up the next: %s after %s", accepted.RemoteAddr(), time.Since(started))
	}
	if !closedByListener(stalled) || time.Since(started) < tunnelPreambleTimeout-100*time.Millisecond {
		t.Fatalf("a silent connection was not closed at the preamble bound (%s)", time.Since(started))
	}
	oversized := offerTunnel(t, inner, "127.0.0.1:6003", func(w io.Writer) { _, _ = w.Write(bytes.Repeat([]byte{'a'}, 200)) })
	if !closedByListener(oversized) {
		t.Fatal("an oversized preamble was not closed")
	}
}

// Connections still reading their preamble are capped all together: one more is closed at once.
func TestTunnelListenerCapsPendingPreambles(t *testing.T) {
	inner := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	l := newTunnelListener(inner, 1)
	defer l.Close()
	offerTunnel(t, inner, "127.0.0.1:6101", func(io.Writer) {}) // holds the only slot until its preamble bound
	started := time.Now()
	over := offerTunnel(t, inner, "127.0.0.1:6102", func(w io.Writer) { _ = carriertunnel.WritePreamble(w, netip.MustParseAddrPort("203.0.113.9:41001")) })
	if !closedByListener(over) || time.Since(started) >= tunnelPreambleTimeout {
		t.Fatalf("a connection over the pending cap was not closed at once (%s)", time.Since(started))
	}
}
