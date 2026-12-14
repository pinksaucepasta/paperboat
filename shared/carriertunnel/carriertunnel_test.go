package carriertunnel

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testHost = "europe-1.runtime.example.test"

func TestHostAndURL(t *testing.T) {
	host, err := Host("Europe-1", "Runtime.Example.Test.")
	if err != nil || host != testHost {
		t.Fatalf("Host = %q, %v", host, err)
	}
	for _, bad := range [][2]string{{"", "runtime.example.test"}, {"a.b", "runtime.example.test"}, {"-a", "runtime.example.test"}, {"a", "test"}, {"a", "runtime..test"}, {"a_b", "runtime.example.test"}, {"machine-1", "runtime.example.test"}} {
		if _, err := Host(bad[0], bad[1]); err == nil {
			t.Fatalf("Host(%q, %q) accepted", bad[0], bad[1])
		}
	}
	u, err := URL(host, TargetRelay)
	if err != nil || u != "wss://"+testHost+Path+"?to=relay" {
		t.Fatalf("URL = %q, %v", u, err)
	}
	if _, err := URL(host, "other"); err == nil {
		t.Fatal("URL accepted an unknown target")
	}
	h, target, err := ParseURL(u)
	if err != nil || h != testHost || target != TargetRelay {
		t.Fatalf("ParseURL = %q %q %v", h, target, err)
	}
	if _, _, err := ParseURL("wss://" + testHost + ":443" + Path + "?to=edge"); err != nil {
		t.Fatalf("explicit 443 refused: %v", err)
	}
	for _, bad := range []string{
		"ws://" + testHost + Path + "?to=edge",
		"https://" + testHost + Path + "?to=edge",
		"wss://" + testHost + ":8443" + Path + "?to=edge",
		"wss://user@" + testHost + Path + "?to=edge",
		"wss://" + testHost + Path + "?to=edge#x",
		"wss://" + testHost + Path + "?to=edge&x=1",
		"wss://" + testHost + Path + "?to=other",
		"wss://" + testHost + Path,
		"wss://" + testHost + Path + "/x?to=edge",
		"wss://EUROPE-1.runtime.example.test" + Path + "?to=edge",
		"wss://127.0.0.1" + Path + "?to=edge",
		"wss://localhost" + Path + "?to=edge",
	} {
		if _, _, err := ParseURL(bad); err == nil {
			t.Fatalf("ParseURL(%q) accepted", bad)
		}
	}
}

func TestPreamble(t *testing.T) {
	for _, addr := range []string{"203.0.113.7:51234", "[2001:db8::1]:443"} {
		var b bytes.Buffer
		if err := WritePreamble(&b, netip.MustParseAddrPort(addr)); err != nil {
			t.Fatal(err)
		}
		b.WriteString("\x16\x03\x01rest") // the inner TLS ClientHello follows
		got, err := ReadPreamble(&b)
		if err != nil || got.String() != addr {
			t.Fatalf("ReadPreamble = %v, %v", got, err)
		}
		if rest := b.String(); rest != "\x16\x03\x01rest" {
			t.Fatalf("preamble read consumed inner bytes; left %q", rest)
		}
	}
	mapped := netip.MustParseAddrPort("[::ffff:203.0.113.7]:5")
	var b bytes.Buffer
	if err := WritePreamble(&b, mapped); err != nil || b.String() != "PBTUN1 203.0.113.7:5\n" {
		t.Fatalf("mapped address written as %q, %v", b.String(), err)
	}
	for _, bad := range []string{"", "PBTUN1 \n", "PBTUN2 1.2.3.4:5\n", "PBTUN1 1.2.3.4\n", "PBTUN1 1.2.3.4:0\n", "PBTUN1 01.2.3.4:5\n", "PBTUN1 1.2.3.4:5", "PBTUN1 " + strings.Repeat("1", 80) + "\n", "PBTUN1 [::ffff:1.2.3.4]:5\n", "PBTUN1 [fe80::1%eth0]:5\n"} {
		if _, err := ReadPreamble(strings.NewReader(bad)); err == nil {
			t.Fatalf("ReadPreamble(%q) accepted", bad)
		}
	}
}

// fixture is a TLS server holding a certificate for testHost, plus a CONNECT proxy that sends every tunnel to it:
// the client dials through a proxy exactly as behind a company firewall.
type fixture struct {
	server   *httptest.Server
	proxy    *httptest.Server
	roots    *x509.CertPool
	handler  *Handler
	connects atomic.Int32
}

func newFixture(t *testing.T, config HandlerConfig) *fixture {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: testHost}, DNSNames: []string{testHost}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	f := &fixture{roots: x509.NewCertPool()}
	f.roots.AddCert(leaf)
	if config.Host == "" {
		config.Host = testHost
	}
	f.handler, err = NewHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.handler.Match(r) {
			f.handler.ServeHTTP(w, r)
			return
		}
		http.Error(w, "route", http.StatusTeapot)
	}))
	f.server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	f.server.StartTLS()
	t.Cleanup(f.server.Close)
	f.proxy = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != testHost+":443" {
			http.Error(w, "proxy", http.StatusForbidden)
			return
		}
		f.connects.Add(1)
		upstream, err := net.Dial("tcp", f.server.Listener.Addr().String())
		if err != nil {
			http.Error(w, "upstream", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		client, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, rw); upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		client.Close()
	}))
	t.Cleanup(f.proxy.Close)
	return f
}

func (f *fixture) dial(ctx context.Context, target Target) (net.Conn, error) {
	proxyURL, _ := url.Parse(f.proxy.URL)
	u, _ := URL(testHost, target)
	return Dial(ctx, DialConfig{URL: u, Proxy: http.ProxyURL(proxyURL), TLS: &tls.Config{RootCAs: f.roots}})
}

func echo(remotes chan<- net.Addr) func(context.Context, net.Conn) {
	return func(_ context.Context, c net.Conn) {
		if remotes != nil {
			remotes <- c.RemoteAddr()
		}
		_, _ = io.Copy(c, c)
	}
}

func TestTunnelThroughProxyCarriesBytes(t *testing.T) {
	remotes := make(chan net.Addr, 1)
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: echo(remotes)}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := f.dial(ctx, TargetEdge)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if f.connects.Load() != 1 {
		t.Fatalf("proxy CONNECTs = %d, want 1", f.connects.Load())
	}
	payload := bytes.Repeat([]byte("inner-tls-record"), 4096) // larger than one message: split across writes
	go func() { _, _ = c.Write(payload) }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("echo mismatch: %v", err)
	}
	remote := (<-remotes).(*net.TCPAddr)
	if !remote.IP.IsLoopback() || remote.Port == 0 {
		t.Fatalf("target saw remote %v, want the outer socket peer", remote)
	}
	if f.handler.active.Load() != 1 {
		t.Fatalf("active = %d", f.handler.active.Load())
	}
}

func TestTunnelRefusals(t *testing.T) {
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: echo(nil)}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := f.dial(ctx, TargetRelay); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("unconfigured target: %v", err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.roots, ServerName: testHost}}}
	base := "https://" + f.server.Listener.Addr().String()
	for name, tc := range map[string]struct {
		method, path, host string
		header             map[string]string
		want               int
	}{
		"origin":     {http.MethodGet, Path + "?to=edge", testHost, map[string]string{"Origin": "https://evil.example", "Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusForbidden},
		"post":       {http.MethodPost, Path + "?to=edge", testHost, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusBadRequest},
		"no upgrade": {http.MethodGet, Path + "?to=edge", testHost, nil, http.StatusBadRequest},
		"extra":      {http.MethodGet, Path + "?to=edge&x=1", testHost, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusNotFound},
		"other host": {http.MethodGet, Path + "?to=edge", "other.example.test", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusTeapot},
		"other path": {http.MethodGet, Path + "x?to=edge", testHost, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusTeapot},
	} {
		req, _ := http.NewRequestWithContext(ctx, tc.method, base+tc.path, nil)
		req.Host = tc.host
		for k, v := range tc.header {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s: status %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
}

func TestTunnelCaps(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	hold := func(_ context.Context, c net.Conn) { <-block }
	var refusedTotal atomic.Int32
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: hold}, MaxTotal: 1, Refused: func(r string) {
		if r == "total" {
			refusedTotal.Add(1)
		}
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := f.dial(ctx, TargetEdge)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := f.dial(ctx, TargetEdge); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("second tunnel over the total cap: %v", err)
	}
	if refusedTotal.Load() != 1 {
		t.Fatalf("total refusals reported = %d", refusedTotal.Load())
	}
	g := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: hold}, MaxPerAddress: 1})
	one, err := g.dial(ctx, TargetEdge)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	if _, err := g.dial(ctx, TargetEdge); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("second tunnel over the per-address cap: %v", err)
	}
}

func TestTunnelOpenRate(t *testing.T) {
	var refused atomic.Int32
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: echo(nil)}, Refused: func(r string) {
		if r == "address" {
			refused.Add(1)
		}
	}})
	now := time.Unix(1_700_000_000, 0)
	f.handler.perAddr.SetClock(func() time.Time { return now }) // no refill while the burst is spent
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := 0; i < int(openRate.Burst); i++ {
		c, err := f.dial(ctx, TargetEdge)
		if err != nil {
			t.Fatalf("open %d within the burst: %v", i, err)
		}
		c.Close()
	}
	if _, err := f.dial(ctx, TargetEdge); err == nil || !strings.Contains(err.Error(), "HTTP 503") || refused.Load() != 1 {
		t.Fatalf("open past the burst: %v (address refusals %d)", err, refused.Load())
	}
}

func TestDialRefusesBadURLAndNeverPresentsIdentity(t *testing.T) {
	if _, err := Dial(context.Background(), DialConfig{URL: "wss://" + testHost + ":8443" + Path + "?to=edge"}); err != ErrURL {
		t.Fatalf("bad URL: %v", err)
	}
	var sawCert atomic.Bool
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: echo(nil)}})
	f.server.TLS.ClientAuth = tls.RequestClientCert
	f.server.TLS.VerifyConnection = func(s tls.ConnectionState) error {
		sawCert.Store(len(s.PeerCertificates) > 0)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	proxyURL, _ := url.Parse(f.proxy.URL)
	u, _ := URL(testHost, TargetEdge)
	someCert := f.server.TLS.Certificates[0]
	c, err := Dial(ctx, DialConfig{URL: u, Proxy: http.ProxyURL(proxyURL), TLS: &tls.Config{RootCAs: f.roots, Certificates: []tls.Certificate{someCert}}})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if sawCert.Load() {
		t.Fatal("outer leg presented a client certificate")
	}
	// Without the test roots the outer leg is verified against the system roots and this private CA fails.
	if _, err := Dial(ctx, DialConfig{URL: u, Proxy: http.ProxyURL(proxyURL)}); err == nil {
		t.Fatal("outer leg accepted a certificate outside the system roots")
	}
}
