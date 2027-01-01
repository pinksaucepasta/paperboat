//go:build linux

package appcore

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

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// gateway is the device's browser gateway at 100.127.0.1, the laptop's 127.100.0.1. It is the laptop's own
// splitdns.Proxy (routes, pages, connection pools, certificate checks; cli/internal/splitdns/proxy.go), fed the same
// published services (inventory.browserRoutes). Only three things are the device's: connections come from the VPN
// stack, a service is dialed by its machine's 100.127.x.y address over the peer connection, and TLS leaves come from
// the device's own root (localCA), for the names of its machines only. The server still authorizes each connection's exact port when it issues the grant.
type gateway struct {
	core        *Core
	guard       *flowGuard
	dialMachine func(ctx context.Context, machineID string, port int) (net.Conn, error)
	blockedPort func(ctx context.Context, machineID string, port int) *lanroute.Refusal                                 // an access rule closes the port
	dialService func(ctx context.Context, serviceID string, port int) (net.Conn, error)                                 // a published LAN host (services.go)
	dialExit    func(ctx context.Context, host string, port uint16) (net.Conn, error)                                   // a public host, through the exit node (exit.go)
	openPackets func(ctx context.Context, machineID string, port int, handler udpflow.Handler) (udplink.Packets, error) // dialMachine for a UDP port
	routes      func() *lanroute.Router                                                                                 // the laptop's route table, on the latest listing
	reread      func(ctx context.Context, name string)                                                                  // resolverDNS.rereadOffline
	server      *http.Server
	conns       chan net.Conn
	closed      chan struct{}
	once        sync.Once

	proxyMu  sync.Mutex
	proxy    *splitdns.Proxy
	domain   string    // the proxy's local domain
	routesAt time.Time // the inventory listing the proxy's routes came from

	certMu sync.Mutex
	certs  map[string]*tls.Certificate
}

const (
	maxCachedLeaves = 256
	handshakeLimit  = 15 * time.Second
)

var errNotLoaded = errors.New("the local machine domain is not known yet")

func newGateway(c *Core, s *session, guard *flowGuard) *gateway {
	g := &gateway{core: c, guard: guard, dialMachine: s.private.DialMachine, blockedPort: s.private.BlockedPort, openPackets: s.private.OpenMachinePackets, conns: make(chan net.Conn),
		closed: make(chan struct{}), certs: map[string]*tls.Certificate{}}
	lan := lanroute.NewRouter(s.private.DialLAN).WithPackets(s.private.OpenLANPackets)
	// The device's own network is outside the TUN's routes (directRanges), so the rule has no networks to leave out.
	exit := exitnode.NewRule(c.exitPath(), func() ([]netip.Prefix, bool) { return nil, true }, nil)
	lan.SetExit(exit)
	g.routes = func() *lanroute.Router {
		machines, services, domain := c.inventory.snapshot()
		exit.Observe(machines, services, domain)
		lan.SetServices(c.inventory.lanServices())
		return lan
	}
	g.dialService = func(ctx context.Context, id string, port int) (net.Conn, error) {
		return g.routes().OpenService(ctx, id, uint16(port))
	}
	g.dialExit = func(ctx context.Context, host string, port uint16) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, flowDialTimeout)
		defer cancel()
		return g.routes().OpenLAN(ctx, host, port)
	}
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
		// HTTPListenAddr is the address http://… pages are opened at (g.Addr); the proxy maps it, and each machine's
		// address, to the bare domain's and the machine's page, as on a laptop.
		p, err := splitdns.NewProxy(splitdns.ProxyConfig{Domain: domain, Domains: g.core.inventory.domains, Routes: routes, DialContext: g.dial, HTTPListenAddr: g.Addr().String(),
			IssueCertificate: g.issueCertificate, AwaitRoute: g.awaitRoute, Listing: g.core.inventory.listing, Offline: g.core.inventory.offlineName, BlockedPort: g.blockedPort, Phone: true})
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
	if g.reread != nil {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		g.reread(r.Context(), g.core.inventory.canonical(strings.TrimSuffix(strings.ToLower(host), ".")))
	}
	p, err := g.currentProxy()
	if err != nil {
		splitdns.WriteError(w, http.StatusServiceUnavailable, "Paperboat is loading", "Paperboat is still loading your machines. Try again in a moment.", true)
		return
	}
	// http://<a device's address>/ is its name's site or page, as http://<a machine's address>/ is the machine's.
	if addr, err := netip.ParseAddr(r.Host); err == nil && r.TLS == nil {
		if host, ok := g.core.inventory.lanAt(addr); ok && host.web && host.name != "" {
			r.Host = host.name
		}
	}
	p.ServeHTTP(w, r)
}

// dial reaches the service the proxy asks for at <machine address>:<port>, over the peer connection to the machine of
// the route the request matched, as the laptop's dial does.
func (g *gateway) dial(ctx context.Context, _, address string) (net.Conn, error) {
	route, ok := splitdns.MatchedRoute(ctx)
	if !ok {
		return nil, errors.New("browser service dial without a matched route")
	}
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	if route.ServiceID != "" {
		return g.dialService(ctx, route.ServiceID, int(target.Port()))
	}
	return g.dialMachine(ctx, route.MachineID, int(target.Port()))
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

// serveNamedTLS looks at the TLS hello on the 443 of a machine's or LAN host's address: a hello for its own name (ours)
// is answered here, as on a laptop; anything else goes to its own 443 untouched, or is reset when it serves no 443 or
// cannot be reached, so a browser's upgraded https attempt falls back to http at once.
func (g *gateway) serveNamedTLS(ctx context.Context, conn net.Conn, ours func(serverName string) bool, serves func() bool, dial func() (net.Conn, error), reset func()) {
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var seen bytes.Buffer
	serverName := helloServerName(io.TeeReader(conn, &seen))
	_ = conn.SetReadDeadline(time.Time{})
	replay := &replayConn{Conn: conn, prefix: seen.Bytes()}
	if ours(serverName) {
		g.serve(replay, true)
		return
	}
	if !serves() {
		reset()
		return
	}
	remote, err := dial()
	if err != nil {
		reset()
		return
	}
	defer remote.Close()
	defer replay.Close()
	bridge(ctx, replay, remote)
}

// isMachineName says whether serverName is the machine's <alias>.<domain>.
func (g *gateway) isMachineName(machineID, serverName string) bool {
	alias, found := strings.CutSuffix(g.core.inventory.canonical(serverName), "."+g.core.inventory.localDomain())
	m, ok := g.core.inventory.machineNamed(alias)
	return found && ok && m.ID == machineID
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
	// The root has no name limit, so this is the limit: names under the server's domain and its machines' names under the others.
	names := g.core.inventory.endings()
	domain := names.DomainOf(name)
	if _, ok := names.Cut(name); !ok {
		if domain = names.Canonical(); domain == "" || name != domain { // the domain's own page
			return tls.Certificate{}, errors.New("the name is not one of this workspace's machines")
		}
	}
	g.certMu.Lock()
	defer g.certMu.Unlock()
	if cert, ok := g.certs[name]; ok && cert.Leaf != nil && time.Until(cert.Leaf.NotAfter) > 24*time.Hour {
		return *cert, nil
	}
	ca, err := g.core.localCA()
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM, keyPEM, err := ca.IssueCertificateFor(domain, []string{name})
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

// caMu is the process's, not a core's: while the app reopens the core for another server or account, the old one may still be
// creating the root both of them load.
var caMu sync.Mutex

// localCA is this device's one root for every domain: created on first use, kept in the app's private storage, and installed by the
// user from the certificate tutorial. A new or changed domain asks for no second one. issueCertificate decides what it signs.
func (c *Core) localCA() (*splitdns.CA, error) {
	caMu.Lock()
	defer caMu.Unlock()
	if c.ca == nil {
		ca, err := splitdns.LoadOrCreateRoot(c.caDir())
		if err != nil {
			return nil, err
		}
		c.ca = ca
	}
	return c.ca, nil
}

func (c *Core) caDir() string { return filepath.Join(c.dataDir, "ca") }

// CACertificatePEM returns the root to install, creating it if needed.
func (c *Core) CACertificatePEM() (string, error) {
	ca, err := c.localCA()
	if err != nil {
		return "", c.encode("ca", failure("ca", "Paperboat could not create this phone's certificate. Try again.", err))
	}
	c.succeeded("ca")
	return string(ca.CertPEM()), nil
}

func (c *Core) caInfo(arguments) (any, error) {
	out := map[string]any{"fingerprint": "", "created": false}
	if _, err := os.Stat(filepath.Join(c.caDir(), "rootCA.pem")); err != nil {
		return out, nil
	}
	ca, err := c.localCA()
	if err != nil {
		return nil, failure("ca", "Paperboat could not read this phone's certificate. Try again.", err)
	}
	block, _ := pem.Decode(ca.CertPEM())
	if block == nil {
		return nil, failure("ca", "This phone's certificate is damaged. Sign out and in again.", nil)
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, failure("ca", "This phone's certificate is damaged. Sign out and in again.", err)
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
