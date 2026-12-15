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
	"net/http/httputil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// gateway is the phone's browser gateway at 100.127.0.1, the laptop's 127.100.0.1 (cli/internal/splitdns/proxy.go):
// http and https for the same names and pages, from the same published services (inventory.browserRoutes), with TLS
// leaves from a local CA constrained to the deployment's domain (splitdns.LoadOrCreateConstrainedCA, ca.go:41). The
// server still authorizes each connection's exact port when it issues the grant.
type gateway struct {
	core    *Core
	session *session
	guard   *flowGuard
	server  *http.Server
	conns   chan net.Conn
	closed  chan struct{}
	once    sync.Once

	certMu   sync.Mutex
	certs    map[string]*tls.Certificate
	ca       *splitdns.CA
	caDomain string
}

type routeKey struct{}

type route struct {
	machineID string
	port      int
	https     bool // the service itself speaks TLS (port 443, or a front desk set to https)
}

const (
	maxCachedLeaves = 256
	handshakeLimit  = 15 * time.Second
)

func newGateway(c *Core, s *session, guard *flowGuard) *gateway {
	g := &gateway{core: c, session: s, guard: guard, conns: make(chan net.Conn), closed: make(chan struct{}), certs: map[string]*tls.Certificate{}}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			r, ok := ctx.Value(routeKey{}).(route)
			if !ok {
				return nil, errors.New("no machine route")
			}
			return s.private.DialMachine(ctx, r.machineID, r.port)
		},
		// The hop to the service is inside Paperboat's encrypted peer connection; a service's own certificate is not
		// for this name, so it is not verified (the laptop gateway does the same, splitdns/browser.go:23-26).
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // see above
		ResponseHeaderTimeout: 2 * time.Minute,
		// The pool is keyed by the browser's host name, not the machine and port behind it: a kept connection could
		// carry the next request for that name to the machine it meant before the routes changed. Each request dials
		// its own stream over the already open peer connection.
		// shortcut: no reuse toward services; key a pool by (machine, port, SNI) like the laptop's httpsTransport if
		// per-request dials ever show in page load times.
		DisableKeepAlives: true,
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			r := pr.In.Context().Value(routeKey{}).(route)
			scheme := "http"
			if r.https {
				scheme = "https"
			}
			pr.Out.URL.Scheme, pr.Out.URL.Host = scheme, pr.In.Host
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		Transport:     transport,
		FlushInterval: -1, // stream (server-sent events, long polls) like the laptop gateway
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "Paperboat could not reach this service on the machine. Check that it is running and that your access rules allow it.", http.StatusBadGateway)
		},
	}
	g.server = &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.route(w, r, proxy) }),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: g.certificate},
	}
	go func() { _ = g.server.Serve(g) }()
	return g
}

// route serves a name as the laptop gateway does (cli/internal/splitdns/proxy.go ServeHTTP): a published service by
// its routes (<port>.<machine>, <name>.<machine>, the front desk), else the same pages: the machine list at the bare
// domain (also http://100.127.0.1, as 127.100.0.1 on a laptop) and a machine's ports at <machine>.<domain>.
func (g *gateway) route(w http.ResponseWriter, r *http.Request, proxy http.Handler) {
	domain := g.core.inventory.localDomain()
	if domain == "" {
		http.Error(w, "Paperboat is still loading your machines. Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	host := strings.TrimSuffix(strings.ToLower(r.Host), ".")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if r.TLS != nil && !strings.EqualFold(strings.TrimSuffix(r.TLS.ServerName, "."), host) {
		http.Error(w, "Unknown or mismatched Paperboat browser host", http.StatusMisdirectedRequest) // as the laptop, proxy.go:259
		return
	}
	if host == vpnGateway.String() {
		host = domain
	}
	routes := g.core.inventory.browserRoutes()
	target, found := splitdns.ResolveBrowserRoute(routes, host, domain)
	machine, label, _ := splitdns.ParseBrowserHostname(host, domain)
	if !found && splitdns.NumericBrowserLabel(label) {
		// A port started since the last listing: the server decides when it issues the grant (service_not_announced).
		if m, ok := g.core.inventory.machineNamed(machine); ok && m.Online && m.State == "online" && m.NetworkApproved {
			if port, err := strconv.Atoi(label); err == nil && port >= 1 && port <= 65535 {
				target, found = splitdns.BrowserRoute{Port: port, MachineID: m.ID, HTTPS: port == 443}, true
			}
		}
	}
	if found {
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeKey{}, route{machineID: target.MachineID, port: target.Port, https: target.HTTPS})))
		return
	}
	if splitdns.GatewayPage(w, r, domain, host, routes) {
		return
	}
	if m, ok := g.core.inventory.machineNamed(machine); ok && !m.Online {
		http.Error(w, m.Alias+" is offline.", http.StatusServiceUnavailable)
		return
	}
	http.Error(w, "Nothing is published at "+host+". Open http://"+domain+" for your machines and their ports.", http.StatusNotFound)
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
// front-desk name and is answered here; anything else goes to the machine's own 443 untouched.
func (g *gateway) serveMachineTLS(ctx context.Context, conn net.Conn, machineID string) {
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
	g.guard.bridgeToMachine(ctx, g.session, replay, machineID, 443)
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

// certificate issues (and caches) a leaf for a name the gateway serves: the bare domain, a published name, or a known
// machine and its numeric ports.
func (g *gateway) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name := strings.ToLower(hello.ServerName)
	domain := g.core.inventory.localDomain()
	_, routed := splitdns.ResolveBrowserRoute(g.core.inventory.browserRoutes(), name, domain)
	machine, label, err := splitdns.ParseBrowserHostname(name, domain)
	switch {
	case domain != "" && (name == domain || routed):
	case err == nil && machine != "" && (label == "" || splitdns.NumericBrowserLabel(label)):
		if _, ok := g.core.inventory.machineNamed(machine); !ok {
			return nil, errors.New("unknown machine")
		}
	default:
		return nil, errors.New("not a Paperboat machine name") // only names the gateway serves get a leaf
	}
	g.certMu.Lock()
	defer g.certMu.Unlock()
	if cert, ok := g.certs[name]; ok && cert.Leaf != nil && time.Until(cert.Leaf.NotAfter) > 24*time.Hour {
		return cert, nil
	}
	if g.ca == nil || g.caDomain != domain {
		if g.ca, err = g.core.localCA(domain); err != nil {
			return nil, err
		}
		g.caDomain = domain
	}
	certPEM, keyPEM, err := g.ca.IssueCertificate([]string{name})
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	if len(g.certs) >= maxCachedLeaves {
		clear(g.certs)
	}
	g.certs[name] = &cert
	return &cert, nil
}

// localCA is this phone's own root for the local domain: created on first use, kept in the app's private storage,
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
			return "", encodeError(err)
		}
	}
	ca, err := c.localCA(c.inventory.localDomain())
	if err != nil {
		return "", encodeError(failure("ca", "Paperboat could not create this phone's certificate. Try again.", err))
	}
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
