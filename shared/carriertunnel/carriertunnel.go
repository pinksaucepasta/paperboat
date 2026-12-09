// Package carriertunnel is the HTTPS fallback for networks whose firewall inspects TLS: a WebSocket on the edge's
// public 443, verified with the system roots and sent through the client's proxy, whose byte stream carries the
// carrier's own pinned mutual TLS unchanged (the edge carrier, or the relay's WSS next to that edge).
//
// The outer leg carries no trust and no secrets: an inspecting proxy that terminates it sees only the inner TLS
// records, and the machine still proves its key with today's TLS 1.3 client certificate inside. Nothing here
// relaxes a pin; the outer leg is transport only. Prior art: Tailscale's control protocol runs its own
// authenticated channel inside an HTTP upgrade for the same reason.
package carriertunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/dnscap"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// Path is the tunnel's only HTTP path.
const Path = "/_paperboat/carrier-tunnel"

// Subprotocol is the tunnel's WebSocket subprotocol; both ends require it.
const Subprotocol = "paperboat-carrier-tunnel-v1"

// Target names what the edge connects a tunnel to. It is a fixed enum: the address behind each comes from the
// edge's own configuration, never from the request.
type Target string

const (
	TargetEdge  Target = "edge"
	TargetRelay Target = "relay"
)

// pingEvery keeps idle tunnels alive through proxies that time out quiet CONNECTs, and finds dead ones.
const (
	pingEvery   = 30 * time.Second
	pingTimeout = 15 * time.Second
	// dialTimeout bounds the outer dial and upgrade when the caller's context has no sooner deadline.
	dialTimeout = 10 * time.Second
)

var (
	// ErrURL is a tunnel URL that is not exactly wss://<host>/_paperboat/carrier-tunnel?to=<edge|relay>.
	ErrURL = errors.New("carrier tunnel URL is invalid")
	// ErrHost is a node label or base domain that cannot form a tunnel name.
	ErrHost = errors.New("carrier tunnel host is invalid")
	// ErrProtocol is an upgrade answered without the tunnel subprotocol.
	ErrProtocol = errors.New("carrier tunnel protocol rejected")
)

func validTarget(t Target) bool { return t == TargetEdge || t == TargetRelay }

// validLabel reports whether s is one lowercase DNS label: letters, digits and inner dashes, at most 63 bytes.
func validLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func validHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !validLabel(l) {
			return false
		}
	}
	// A name, never an address: the top-level label holds a letter (rules out 127.0.0.1 and other IP literals).
	return strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return r >= 'a' && r <= 'z' })
}

// Host is the tunnel name of a node. nodeLabel is the first DNS label of the node's NodeName ("<region>-<label>");
// runtimeBaseDomain is the edge's runtime_base_domain, whose platform wildcard certificate every edge already
// serves. This is the only place the name is decided: the server publishes it and the edge answers for it.
func Host(nodeLabel, runtimeBaseDomain string) (string, error) {
	nodeLabel = strings.ToLower(nodeLabel)
	runtimeBaseDomain = strings.ToLower(strings.TrimSuffix(runtimeBaseDomain, "."))
	// machine-* names belong to machines' runtime hosts under the same domain; a tunnel must never take one.
	if !validLabel(nodeLabel) || strings.HasPrefix(nodeLabel, "machine-") || !validHostname(runtimeBaseDomain) {
		return "", ErrHost
	}
	host := nodeLabel + "." + runtimeBaseDomain
	if len(host) > 253 {
		return "", ErrHost
	}
	return host, nil
}

// URL builds the tunnel URL for host and target (port 443 implied).
func URL(host string, t Target) (string, error) {
	host = strings.ToLower(host)
	if !validHostname(host) || !validTarget(t) {
		return "", ErrURL
	}
	return "wss://" + host + Path + "?to=" + string(t), nil
}

// ParseURL is the client's strict check of a server-supplied tunnel URL: wss, no userinfo, port empty or 443, the
// exact path, a query of exactly to=<edge|relay>, no fragment. It returns the lowercase host and the target.
func ParseURL(raw string) (string, Target, error) {
	if len(raw) > 512 {
		return "", "", ErrURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawFragment != "" || u.Path != Path || u.RawPath != "" {
		return "", "", ErrURL
	}
	if port := u.Port(); port != "" && port != "443" {
		return "", "", ErrURL
	}
	host := u.Hostname()
	if host != strings.ToLower(host) || !validHostname(host) {
		return "", "", ErrURL
	}
	if u.RawQuery != "to="+string(TargetEdge) && u.RawQuery != "to="+string(TargetRelay) {
		return "", "", ErrURL
	}
	return host, Target(strings.TrimPrefix(u.RawQuery, "to=")), nil
}

// DialConfig configures one outer dial.
type DialConfig struct {
	// URL comes from signed or server-built data only; Dial checks it with ParseURL.
	URL string
	// Proxy is the client's proxy choice (administrator, environment, then the OS proxy including PAC); nil dials direct.
	Proxy func(*http.Request) (*url.URL, error)
	// TLS replaces the outer TLS config (tests only). nil verifies with the system roots, so a company CA works.
	TLS *tls.Config
}

// Dial opens the outer WebSocket and returns its byte stream. The caller runs the inner pinned TLS on it; closing
// the returned conn closes the tunnel.
func Dial(ctx context.Context, c DialConfig) (net.Conn, error) {
	host, _, err := ParseURL(c.URL)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.TLS != nil {
		config = c.TLS.Clone()
	}
	config.ServerName = host
	config.NextProtos = []string{"http/1.1"}                    // the upgrade needs HTTP/1.1; never h2
	config.Certificates, config.GetClientCertificate = nil, nil // the outer leg never presents an identity
	transport := &http.Transport{
		TLSClientConfig:        config,
		ForceAttemptHTTP2:      false,
		TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSHandshakeTimeout:    dialTimeout,
		ResponseHeaderTimeout:  dialTimeout,
		MaxResponseHeaderBytes: 16 << 10,
		DisableCompression:     true,
	}
	// One proxy answer decides both the route and the dialer, so a PAC that varies per call cannot split them.
	via, err := proxyFor(c.Proxy, host)
	if err != nil {
		return nil, fmt.Errorf("carrier tunnel proxy: %w", err)
	}
	transport.Proxy = func(*http.Request) (*url.URL, error) { return via, nil }
	if via == nil {
		// No proxy: dial the address the tunnel host last verified at, so the tunnel works while DNS is down. Through a
		// proxy the proxy resolves the name, and net/http would hand this dialer an https proxy's address.
		transport.DialTLSContext = httptransport.CachedDialTLS(tunnelDial, config)
	}
	defer transport.CloseIdleConnections()
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	ws, response, err := websocket.Dial(dialCtx, c.URL, &websocket.DialOptions{
		HTTPClient:      &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Subprotocols:    []string{Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("carrier tunnel upgrade refused with HTTP %d: %w", response.StatusCode, err)
		}
		return nil, fmt.Errorf("carrier tunnel dial: %w", err)
	}
	if ws.Subprotocol() != Subprotocol {
		_ = ws.Close(websocket.StatusPolicyViolation, "carrier tunnel protocol required")
		return nil, ErrProtocol
	}
	return newConn(ws, nil), nil
}

// tunnelDial opens the outer TCP connection of a direct tunnel, with a resolver of its own (dnscap); tests replace it.
var tunnelDial = func(ctx context.Context, network, address string) (net.Conn, error) {
	return (&net.Dialer{Resolver: dnscap.New()}).DialContext(ctx, network, address)
}

// proxyFor is the proxy choice for the tunnel to host (nil: direct), asked once with the request net/http will make.
func proxyFor(proxy func(*http.Request) (*url.URL, error), host string) (*url.URL, error) {
	if proxy == nil {
		return nil, nil
	}
	return proxy(&http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: "https", Host: host, Path: Path}, Host: host, Header: http.Header{}})
}

// conn is a tunnel's byte stream: the WebSocket's binary messages as a net.Conn, its lifetime its own (not the
// dial's or a request's), with a keepalive ping and an optional fixed remote address.
type conn struct {
	net.Conn
	ws     *websocket.Conn
	cancel context.CancelFunc
	remote net.Addr
	once   sync.Once
}

func newConn(ws *websocket.Conn, remote net.Addr) *conn {
	// NetConn streams each message into Read (it never holds a whole message), so it disables the message size
	// limit on purpose: a large message from a hostile proxy costs no memory.
	// A deadline that fires during a Read or Write closes the whole tunnel (unlike TCP), so callers must never use
	// SetReadDeadline as a poll on this conn.
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{Conn: websocket.NetConn(ctx, ws, websocket.MessageBinary), ws: ws, cancel: cancel, remote: remote}
	go c.keepalive(ctx)
	return c
}

func (c *conn) keepalive(ctx context.Context) {
	ticker := time.NewTicker(pingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := c.ws.Ping(pingCtx) // answered while the inner layer reads; a tunnel nobody reads is not kept
		cancel()
		if err != nil && ctx.Err() == nil {
			_ = c.Close()
			return
		}
	}
}

func (c *conn) RemoteAddr() net.Addr {
	if c.remote != nil {
		return c.remote
	}
	return c.Conn.RemoteAddr()
}

func (c *conn) Close() error {
	var err error
	c.once.Do(func() {
		err = c.Conn.Close()
		c.cancel()
	})
	return err
}

// HandlerConfig configures the edge's tunnel endpoint.
type HandlerConfig struct {
	// Host is the exact host the handler answers for (this node's tunnel name, from Host).
	Host string
	// Targets connects a tunnel. conn.RemoteAddr is the outer socket's peer as the HTTP server saw it (never a
	// forwarded header). The tunnel closes when the function returns.
	Targets map[Target]func(ctx context.Context, conn net.Conn)
	// MaxPerAddress and MaxTotal bound concurrent tunnels per client address (IPv4, or IPv6 /64) and overall.
	// A company's users share one address, so MaxPerAddress is generous; the inner listeners' own pre-handshake
	// limits still apply per address. Zero takes the defaults.
	MaxPerAddress, MaxTotal int
	// Refused, when set, is told each refusal's reason (bounded set) for metrics.
	Refused func(reason string)
}

// Default tunnel bounds.
const (
	DefaultMaxPerAddress = 512
	DefaultMaxTotal      = 16384
)

// openRate bounds how fast one address opens tunnels (the edge's WebSocket upgrade rate), so a few addresses that
// re-open tunnels cannot keep the total cap full.
var openRate = addrlimit.Rate{PerSecond: 20, Burst: 40}

// Handler is the edge's tunnel endpoint.
type Handler struct {
	host    string
	targets map[Target]func(context.Context, net.Conn)
	perAddr *addrlimit.Limiter
	max     int64
	active  atomic.Int64
	refused func(string)
}

// NewHandler returns the tunnel endpoint for c. Register it ahead of route lookup and send it only requests for
// which Match is true, so no tunnel or preview can take the name.
func NewHandler(c HandlerConfig) (*Handler, error) {
	host := strings.ToLower(strings.TrimSuffix(c.Host, "."))
	if !validHostname(host) || len(c.Targets) == 0 {
		return nil, ErrHost
	}
	targets := make(map[Target]func(context.Context, net.Conn), len(c.Targets))
	for t, f := range c.Targets {
		if !validTarget(t) || f == nil {
			return nil, ErrURL
		}
		targets[t] = f
	}
	perAddress, total := c.MaxPerAddress, c.MaxTotal
	if perAddress <= 0 {
		perAddress = DefaultMaxPerAddress
	}
	if total <= 0 {
		total = DefaultMaxTotal
	}
	refused := c.Refused
	if refused == nil {
		refused = func(string) {}
	}
	return &Handler{host: host, targets: targets, perAddr: addrlimit.New(openRate, openRate, perAddress), max: int64(total), refused: refused}, nil
}

// Match reports whether r is addressed to the tunnel: the exact host (any port) and the exact path.
func (h *Handler) Match(r *http.Request) bool {
	host := r.Host
	if hostOnly, _, err := net.SplitHostPort(host); err == nil {
		host = hostOnly
	}
	return strings.EqualFold(strings.TrimSuffix(host, "."), h.host) && r.URL != nil && r.URL.Path == Path
}

func (h *Handler) refuse(w http.ResponseWriter, status int, reason string) {
	h.refused(reason)
	http.Error(w, http.StatusText(status), status)
}

// ServeHTTP upgrades a tunnel request and connects it to its target.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.Match(r) {
		h.refuse(w, http.StatusNotFound, "not_tunnel")
		return
	}
	if r.TLS == nil {
		h.refuse(w, http.StatusNotFound, "plaintext")
		return
	}
	if r.Method != http.MethodGet || r.ProtoMajor != 1 || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		h.refuse(w, http.StatusBadRequest, "not_upgrade")
		return
	}
	if _, browser := r.Header["Origin"]; browser {
		h.refuse(w, http.StatusForbidden, "origin")
		return
	}
	query := r.URL.RawQuery
	target, ok := Target(strings.TrimPrefix(query, "to=")), strings.HasPrefix(query, "to=")
	connect := h.targets[target]
	if !ok || !validTarget(target) || connect == nil {
		h.refuse(w, http.StatusNotFound, "target")
		return
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		h.refuse(w, http.StatusBadRequest, "remote_address")
		return
	}
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	if h.active.Add(1) > h.max {
		h.active.Add(-1)
		h.refuse(w, http.StatusServiceUnavailable, "total")
		return
	}
	defer h.active.Add(-1)
	release, ok := h.perAddr.Admit(remote.Addr().String(), true)
	if !ok {
		h.refuse(w, http.StatusServiceUnavailable, "address")
		return
	}
	defer release()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		h.refused("upgrade")
		return
	}
	if ws.Subprotocol() != Subprotocol {
		h.refused("subprotocol")
		_ = ws.Close(websocket.StatusPolicyViolation, "carrier tunnel protocol required")
		return
	}
	c := newConn(ws, net.TCPAddrFromAddrPort(remote))
	defer c.Close()
	connect(r.Context(), c)
}

// Active is how many tunnels are open now.
func (h *Handler) Active() int { return int(h.active.Load()) }

// preamble is "PBTUN1 <addr:port>\n"; maxPreamble bounds its read.
const (
	preambleMagic = "PBTUN1 "
	maxPreamble   = 64
)

// ErrPreamble is a missing, oversized or malformed relay preamble.
var ErrPreamble = errors.New("carrier tunnel preamble is invalid")

// WritePreamble sends the outer client's address first on the edge's loopback connection to the co-located relay,
// so the relay's per-address limits and logs see the real client.
func WritePreamble(w io.Writer, client netip.AddrPort) error {
	if !client.IsValid() || client.Addr().Zone() != "" {
		return ErrPreamble
	}
	line := preambleMagic + netip.AddrPortFrom(client.Addr().Unmap(), client.Port()).String() + "\n"
	if len(line) > maxPreamble {
		return ErrPreamble
	}
	_, err := io.WriteString(w, line)
	return err
}

// ReadPreamble reads the preamble one byte at a time, so nothing after it is consumed: the inner TLS starts at the
// next byte.
func ReadPreamble(r io.Reader) (netip.AddrPort, error) {
	var line []byte
	var b [1]byte
	for len(line) < maxPreamble {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return netip.AddrPort{}, ErrPreamble
		}
		if b[0] == '\n' {
			s, ok := strings.CutPrefix(string(line), preambleMagic)
			if !ok {
				return netip.AddrPort{}, ErrPreamble
			}
			client, err := netip.ParseAddrPort(s)
			if err != nil || client.Addr().Zone() != "" || client.Addr().Is4In6() || client.Port() == 0 || client.String() != s {
				return netip.AddrPort{}, ErrPreamble
			}
			return client, nil
		}
		line = append(line, b[0])
	}
	return netip.AddrPort{}, ErrPreamble
}
