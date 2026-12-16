package mobile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// gateway is the device's browser gateway at 100.127.0.1, the laptop's 127.100.0.1. It is the laptop's own
// splitdns.Proxy (routes, pages, connection pools, certificate checks; cli/internal/splitdns/proxy.go), fed the same
// published services (inventory.browserRoutes). Only three things are the device's: connections come from the VPN
// stack, a service is dialed by its machine's 100.127.x.y address over the peer connection, and TLS leaves come from
// the device's local CA constrained to the deployment's domain (splitdns.LoadOrCreateConstrainedCA, ca.go:41). The
// server still authorizes each connection's exact port when it issues the grant.
type gateway struct {
	core        *Core
	guard       *flowGuard
	dialMachine func(ctx context.Context, machineID string, port int) (net.Conn, error)
	server      *http.Server
	conns       chan net.Conn
	closed      chan struct{}
	once        sync.Once

	proxyMu  sync.Mutex
	proxy    *splitdns.Proxy
	domain   string    // the proxy's local domain
	routesAt time.Time // the inventory listing the proxy's routes came from

	certMu   sync.Mutex
	certs    map[string]*tls.Certificate
	ca       *splitdns.CA
	caDomain string
}

const (
	maxCachedLeaves = 256
	handshakeLimit  = 15 * time.Second
)

var errNotLoaded = errors.New("the local machine domain is not known yet")

func newGateway(c *Core, s *session, guard *flowGuard) *gateway {
	g := &gateway{core: c, guard: guard, dialMachine: s.private.DialMachine, conns: make(chan net.Conn),
		closed: make(chan struct{}), certs: map[string]*tls.Certificate{}}
	g.server = &http.Server{
		Handler:           http.HandlerFunc(g.serveHTTP),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			p, err := g.currentProxy()
			if err != nil {
				return nil, err
			}
			return p.GetCertificate(hello)
		}},
	}
	go func() { _ = g.server.Serve(g) }()
	return g
}

// currentProxy is the laptop proxy over the latest listing: made once the local domain is known, and given new routes
// whenever the inventory changed (SetRoutes retires connections toward any address that moved).
func (g *gateway) currentProxy() (*splitdns.Proxy, error) {
	g.proxyMu.Lock()
	defer g.proxyMu.Unlock()
	domain, routes, at := g.core.inventory.routeSnapshot() // under proxyMu: an older listing never replaces a newer one
	switch {
	case g.proxy == nil || domain != g.domain:
		if domain == "" {
			return nil, errNotLoaded
		}
		p, err := splitdns.NewProxy(splitdns.ProxyConfig{Domain: domain, Routes: routes, DialContext: g.dial,
			IssueCertificate: g.issueCertificate, AwaitRoute: g.awaitRoute})
		if err != nil {
			return nil, err
		}
		g.stopProxy()
		g.proxy, g.domain, g.routesAt = p, domain, at
	case !at.Equal(g.routesAt):
		if err := g.proxy.SetRoutes(routes, nil); err != nil {
			return nil, err
		}
		g.routesAt = at
	}
	return g.proxy, nil
}

// serveHTTP hands every request to the laptop proxy; http://100.127.0.1 is the bare domain's page there, as
// 127.100.0.1 is on a laptop, and http://<machine address> (a machine with nothing on 80) is that machine's page.
func (g *gateway) serveHTTP(w http.ResponseWriter, r *http.Request) {
	p, err := g.currentProxy()
	if err != nil {
		splitdns.WriteError(w, http.StatusServiceUnavailable, "Paperboat is loading", "Paperboat is still loading your machines. Try again in a moment.", true)
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	if host == vpnGateway.String() {
		r.Host = g.core.inventory.localDomain()
	} else if addr, err := netip.ParseAddr(host); err == nil && g.core.inventory.pageHost(addr) != "" {
		r.Host = g.core.inventory.pageHost(addr)
	}
	p.ServeHTTP(w, r)
}

// dial reaches the service the proxy asks for at <machine address>:<port>, over the peer connection to the machine of
// the route the request matched, as the laptop's dial does.
func (g *gateway) dial(ctx context.Context, _, address string) (net.Conn, error) {
	machineID, ok := splitdns.RouteMachine(ctx)
	if !ok {
		return nil, errors.New("browser service dial without a matched route")
	}
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	return g.dialMachine(ctx, machineID, int(target.Port()))
}

// stopProxy closes the kept connections of the proxy being replaced or shut down. The caller holds proxyMu.
func (g *gateway) stopProxy() {
	if g.proxy != nil {
		_ = g.proxy.Stop(context.Background()) // no listeners of its own: this only closes idle connections
	}
}

// awaitRoute lets a TLS hello for a port started since the last listing wait for a fresh one, as the laptop's does.
func (g *gateway) awaitRoute(ctx context.Context, _ string) bool {
	if _, _, err := g.core.refreshInventory(ctx); err != nil {
		return false
	}
	_, err := g.currentProxy()
	return err == nil
}

// Accept, Close and Addr make the gateway the http.Server's listener: connections come from the VPN stack.
func (g *gateway) Accept() (net.Conn, error) {
	select {
	case conn := <-g.conns:
		return conn, nil
	case <-g.closed:
		return nil, net.ErrClosed
	}
}

func (g *gateway) Close() error   { return nil }
func (g *gateway) Addr() net.Addr { return &net.TCPAddr{IP: vpnGateway.AsSlice(), Port: 80} }

func (g *gateway) close() {
	g.once.Do(func() {
		close(g.closed)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if g.server.Shutdown(ctx) != nil {
			_ = g.server.Close() // in-flight proxied requests end now, not when their peers give up
		}
		g.proxyMu.Lock()
		g.stopProxy()
		g.proxyMu.Unlock()
	})
}

// serve hands one VPN connection to the http server, wrapped in TLS for port 443.
func (g *gateway) serve(conn net.Conn, secure bool) {
	if secure {
		// net/http times nothing before the request header, so the handshake gets its own bound here.
		secured := tls.Server(conn, g.server.TLSConfig)
		_ = secured.SetDeadline(time.Now().Add(handshakeLimit))
		if err := secured.Handshake(); err != nil {
			_ = secured.Close()
			return
		}
		_ = secured.SetDeadline(time.Time{})
		conn = secured
	}
	select {
	case g.conns <- conn:
	case <-g.closed:
		_ = conn.Close()
	}
}

// serveMachineTLS looks at the TLS hello on a machine address's 443: a hello for <alias>.<domain> is the laptop's
// front-desk name and is answered here; anything else goes to the machine's own 443 untouched, or is reset when the
// machine serves no 443 or cannot be reached, so a browser's upgraded https attempt falls back to http at once
// (chromium https_upgrades_interceptor.cc: every net error but a few transient ones falls back).
func (g *gateway) serveMachineTLS(ctx context.Context, conn net.Conn, machineID string, serves func() bool, reset func()) {
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var seen bytes.Buffer
	serverName := helloServerName(io.TeeReader(conn, &seen))
	_ = conn.SetReadDeadline(time.Time{})
	replay := &replayConn{Conn: conn, prefix: seen.Bytes()}
	domain := g.core.inventory.localDomain()
	if m, ok := g.core.inventory.machineNamed(strings.TrimSuffix(serverName, "."+domain)); ok && m.ID == machineID && domain != "" && strings.HasSuffix(serverName, "."+domain) {
		g.guard.done(machineID) // answered here; the proxy dials the front desk under its own bounds
		g.serve(replay, true)
		return
	}
	defer g.guard.done(machineID)
	if !serves() {
		reset()
		return
	}
	remote, err := g.guard.dial(ctx, g.dialMachine, machineID, 443)
	if err != nil {
		reset()
		return
	}
	defer remote.Close()
	defer replay.Close()
	bridge(ctx, replay, remote)
}

// helloServerName reads a TLS ClientHello and returns its SNI ("" when it is not TLS or names nothing). The handshake is
// abandoned at the hello; the caller replays the bytes read.
func helloServerName(r io.Reader) string {
	var name string
	_ = tls.Server(readOnlyConn{r}, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		name = strings.ToLower(hello.ServerName)
		return nil, errors.New("hello read")
	}}).Handshake()
	return name
}

type readOnlyConn struct{ r io.Reader }

func (c readOnlyConn) Read(p []byte) (int, error)     { return c.r.Read(p) }
func (readOnlyConn) Write(p []byte) (int, error)      { return 0, io.ErrClosedPipe }
func (readOnlyConn) Close() error                     { return nil }
func (readOnlyConn) LocalAddr() net.Addr              { return nil }
func (readOnlyConn) RemoteAddr() net.Addr             { return nil }
func (readOnlyConn) SetDeadline(time.Time) error      { return nil }
func (readOnlyConn) SetReadDeadline(time.Time) error  { return nil }
func (readOnlyConn) SetWriteDeadline(time.Time) error { return nil }

// replayConn returns the already-read prefix before reading on.
type replayConn struct {
	net.Conn
	prefix []byte
}

func (c *replayConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *replayConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

// issueCertificate signs (and caches) a leaf for a name the proxy already checked it serves (Proxy.GetCertificate).
func (g *gateway) issueCertificate(_ context.Context, name string) (tls.Certificate, error) {
	domain := g.core.inventory.localDomain()
	g.certMu.Lock()
	defer g.certMu.Unlock()
	if cert, ok := g.certs[name]; ok && cert.Leaf != nil && time.Until(cert.Leaf.NotAfter) > 24*time.Hour {
		return *cert, nil
	}
	if g.ca == nil || g.caDomain != domain {
		ca, err := g.core.localCA(domain)
		if err != nil {
			return tls.Certificate{}, err
		}
		g.ca, g.caDomain = ca, domain
	}
	certPEM, keyPEM, err := g.ca.IssueCertificate([]string{name})
	if err != nil {
		return tls.Certificate{}, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(g.certs) >= maxCachedLeaves {
		clear(g.certs)
	}
	g.certs[name] = &cert
	return cert, nil
}

// localCA is this device's own root for the local domain: created on first use, kept in the app's private storage,
// and installed by the user from the certificate tutorial. It can sign only names under the domain.
func (c *Core) localCA(domain string) (*splitdns.CA, error) {
	if domain == "" {
		return nil, errors.New("the local machine domain is not known yet")
	}
	return splitdns.LoadOrCreateConstrainedCA(filepath.Join(c.dataDir, "ca", domain), domain)
}

// CACertificatePEM returns the root to install, creating it if needed.
func (c *Core) CACertificatePEM() (string, error) {
	if c.inventory.localDomain() == "" {
		if _, _, err := c.refreshInventory(c.lifetime); err != nil {
			return "", c.encode("ca", err)
		}
	}
	ca, err := c.localCA(c.inventory.localDomain())
	if err != nil {
		return "", c.encode("ca", failure("ca", "Paperboat could not create this device's certificate. Try again.", err))
	}
	c.succeeded("ca")
	return string(ca.CertPEM()), nil
}

func (c *Core) caInfo(arguments) (any, error) {
	domain := c.inventory.localDomain()
	if domain == "" {
		if _, d, err := c.refreshInventory(c.lifetime); err != nil {
			return nil, err
		} else {
			domain = d
		}
	}
	out := map[string]any{"domain": domain, "fingerprint": "", "created": false}
	if _, err := os.Stat(filepath.Join(c.dataDir, "ca", domain)); err != nil {
		return out, nil
	}
	ca, err := c.localCA(domain)
	if err != nil {
		return nil, failure("ca", "Paperboat could not read this device's certificate. Try again.", err)
	}
	block, _ := pem.Decode(ca.CertPEM())
	if block == nil {
		return nil, failure("ca", "This device's certificate is damaged. Sign out and in again.", nil)
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, failure("ca", "This device's certificate is damaged. Sign out and in again.", err)
	}
	sum := sha256.Sum256(root.Raw)
	out["fingerprint"], out["created"] = formatFingerprint(hex.EncodeToString(sum[:])), true
	out["subject"] = root.Subject.CommonName
	out["expires"] = root.NotAfter.UTC().Format(time.RFC3339)
	return out, nil
}

func formatFingerprint(hexSum string) string {
	var b strings.Builder
	for i := 0; i < len(hexSum); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(strings.ToUpper(hexSum[i : i+2]))
	}
	return b.String()
}
