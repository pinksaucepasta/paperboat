package derpquic

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/relay/nodetls"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/net/wsconn"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/types/key"
)

const (
	wssDialTimeout = 5 * time.Second  // credential, direct dial and upgrade
	tunnelTimeout  = 10 * time.Second // the carrier tunnel's attempt after a failed direct dial (carriertunnel's own dial bound)
)

type WSSClientConfig struct {
	URL             string
	DialAddress     string // host:port a direct connection to URL's host dials instead (its verified address); "" looks it up
	TLS             *tls.Config
	Credential      func(context.Context) (string, error)
	RenewCredential func(context.Context) (string, error) // nil uses Credential for live renewals
	Namespace       [32]byte
	GenerationDisco key.DiscoPublic
	Process         Process                                                   // ClientConfig.Process
	PeerProcess     func(peer key.NodePublic, b []byte) Process               // ClientConfig.PeerProcess
	Accept          func(peer key.NodePublic, process Process, b []byte) bool // ClientConfig.Accept
	Gone            func(peer key.NodePublic, process Process)                // ClientConfig.Gone
	Outdated        func(generation uint64)                                   // ClientConfig.Outdated
	Proxy           func(*http.Request) (*url.URL, error)
	// Tunnel, when set, opens the relay's carrier tunnel (shared/carriertunnel) through the edge's public HTTPS: tried
	// after the direct dial fails for a reason other than a relay decision. The same pinned TLS, upgrade and frames
	// run inside it; it carries no trust of its own.
	Tunnel func(context.Context) (net.Conn, error)
	// PublicPort, when set and there is no Tunnel, is the node's public HTTPS port (443), where the same service answers
	// (nodemesh.RelayWSSALPN): it takes the Tunnel's place for a relay without a public certificate.
	PublicPort int
}

// secondWay reports whether the relay has another way in than its own port.
func (c WSSClientConfig) secondWay() bool { return c.Tunnel != nil || c.PublicPort != 0 }

type WSSClient struct {
	config       WSSClientConfig
	ctx          context.Context
	cancel       context.CancelFunc
	connectGate  chan struct{}
	mu           sync.Mutex
	current      *wssClientConn
	observed     atomic.Pointer[wssClientConn]
	generation   int
	refusal      error
	refusedToken string // the credential the relay refused
}

type wssClientConn struct {
	token           string // the credential this connection was admitted with
	ctx             context.Context
	cancel          context.CancelFunc
	ws              *websocket.Conn
	conn            net.Conn
	receive         chan packet
	generation      int
	namespace       [32]byte
	generationDisco key.DiscoPublic
	writeMu         sync.Mutex
	pingMu          sync.Mutex
	pings           map[[8]byte]chan struct{}
	workers         sync.WaitGroup
	errMu           sync.Mutex
	err             error
}

func NewWSSClient(config WSSClientConfig) *WSSClient {
	ctx, cancel := context.WithCancel(context.Background())
	return &WSSClient{config: config, ctx: ctx, cancel: cancel, connectGate: make(chan struct{}, 1)}
}

func classifyWSS(err error) error {
	if err == nil {
		return nil
	}
	switch websocket.CloseStatus(err) {
	case 4001:
		return retainDecision(ErrAdmission, err)
	case 4002:
		return retainDecision(ErrProtocol, err)
	case 4003:
		return retainDecision(ErrOverload, err)
	case 4004:
		return retainDecision(ErrExpired, err)
	case 4005:
		return retainDecision(ErrDraining, err)
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return retainDecision(ErrAdmission, err)
	}
	return err
}

func (c *WSSClient) ensure(ctx context.Context) (*wssClientConn, error) {
	if err := acquireConnect(ctx, c.ctx, c.connectGate); err != nil {
		return nil, err
	}
	defer releaseConnect(c.connectGate)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return nil, ErrClosed
	}
	if err := refused(ctx, c.config.Credential, &c.refusal, &c.refusedToken); err != nil {
		return nil, err
	}
	if old := c.current; old != nil {
		if old.ctx.Err() == nil {
			return old, nil
		}
		old.workers.Wait()
		old.errMu.Lock()
		ended := old.err
		old.errMu.Unlock()
		c.current = nil
		c.observed.Store(nil)
		if rememberRefusal(ended) {
			c.refusal, c.refusedToken = ended, old.token
			return nil, ended
		}
	}
	if c.config.TLS == nil || c.config.TLS.InsecureSkipVerify && c.config.TLS.VerifyConnection == nil && c.config.TLS.VerifyPeerCertificate == nil || len(c.config.TLS.Certificates) != 1 || c.config.Credential == nil || c.config.URL == "" {
		c.refusal = ErrAdmission
		return nil, c.refusal
	}
	budget := wssDialTimeout
	if c.config.secondWay() {
		budget += tunnelTimeout // the tunnel's own time, not what the direct dial leaves
	}
	dialCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	token, err := c.config.Credential(dialCtx)
	var parts []string
	if err == nil {
		parts, err = grantParts(token)
	}
	if err != nil {
		if dialCtx.Err() != nil {
			return nil, dialCtx.Err()
		}
		if errors.Is(err, ErrExpired) {
			return nil, retainDecision(ErrExpired, err)
		}
		c.refusal, c.refusedToken = retainDecision(ErrAdmission, err), ""
		return nil, c.refusal
	}
	ws, response, err := c.dial(dialCtx)
	if err != nil {
		if response != nil && response.StatusCode == http.StatusUnauthorized {
			c.refusal, c.refusedToken = retainDecision(ErrAdmission, err), token
			return nil, c.refusal
		}
		return nil, classifyWSS(err)
	}
	if ws.Subprotocol() != WSSSubprotocol {
		_ = ws.Close(websocket.StatusPolicyViolation, "relay protocol mismatch")
		c.refusal, c.refusedToken = ErrProtocol, token
		return nil, c.refusal
	}
	connCtx, connCancel := context.WithCancel(c.ctx)
	ws.SetReadLimit(MaxControl + 5)
	nc := wsconn.NetConn(connCtx, ws, websocket.MessageBinary, c.config.URL)
	fail := func(err error) (*wssClientConn, error) {
		connCancel()
		_ = ws.Close(websocket.StatusInternalError, "relay setup failed")
		err = classifyWSS(err)
		if rememberRefusal(err) {
			c.refusal, c.refusedToken = err, token
		}
		return nil, err
	}
	_ = nc.SetDeadline(time.Now().Add(5 * time.Second))
	if err = writeProcess(nc, c.config.Process); err != nil {
		return fail(err)
	}
	if err = writeAuthRequest(nc, parts, c.config.Namespace, c.config.GenerationDisco); err != nil {
		return fail(err)
	}
	kind, b, err := readFrame(nc)
	if err != nil {
		return fail(err)
	}
	if kind != frameReady || len(b) != 0 {
		return fail(ErrProtocol)
	}

	_ = nc.SetDeadline(time.Time{})
	c.generation++
	cc := &wssClientConn{token: token, namespace: c.config.Namespace, generationDisco: c.config.GenerationDisco, ctx: connCtx, cancel: connCancel, ws: ws, conn: nc, receive: make(chan packet, receiveDepth), generation: c.generation, pings: make(map[[8]byte]chan struct{})}
	c.current = cc
	c.observed.Store(cc)
	cc.workers.Add(2)
	go c.read(cc)
	go c.refresh(cc)
	return cc, nil
}

// dial opens the WebSocket: directly (or through the configured proxy), then through public 443 when the
// direct dial fails and the relay has not decided anything (no response, or no upgrade without a refusal).
func (c *WSSClient) dial(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	directCtx := ctx
	if c.config.secondWay() {
		// The direct dial gets what QUIC gets (FallbackCarrier); the tunnel then has its own tunnelTimeout.
		var cancel context.CancelFunc
		directCtx, cancel = context.WithTimeout(ctx, preferredAttemptTimeout)
		defer cancel()
	}
	proxy := c.config.Proxy
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	parsed, parseErr := url.Parse(c.config.URL)
	// Behind a proxy only 443 is asked for: a CONNECT to another port is what company proxies refuse or inspect (golden
	// G-59), and the tunnel carries the same WebSocket on 443 through the proxy. Tailscale's DERP client CONNECTs only
	// to :443 (~/ref/tailscale/derp/derphttp/derphttp_client.go dialNodeUsingProxy).
	if c.config.secondWay() && parseErr == nil && parsed.Port() != "" && parsed.Port() != "443" {
		// Asked as the https request the WebSocket dial makes: an environment proxy answers nil for a wss URL.
		asked := *parsed
		asked.Scheme = "https"
		if via, _ := proxy(&http.Request{Method: http.MethodGet, URL: &asked, Host: asked.Host, Header: http.Header{}}); via != nil {
			return c.dialPublic(ctx, parsed, proxy)
		}
	}
	var inspected atomic.Bool // set on the transport's dial goroutine, which can outlive a canceled Dial
	direct := c.config.TLS.Clone()
	if pinned := direct.VerifyConnection; pinned != nil && parseErr == nil {
		name := direct.ServerName
		if name == "" {
			name = parsed.Hostname()
		}
		direct.VerifyConnection = func(state tls.ConnectionState) error {
			err := pinned(state)
			if errors.Is(err, nodetls.ErrIdentity) && verifiesUnderSystemRoots(state, name) {
				inspected.Store(true)
			}
			return err
		}
	}
	transport := &http.Transport{Proxy: proxy, TLSClientConfig: direct, ForceAttemptHTTP2: false}
	if host, _, err := net.SplitHostPort(c.config.DialAddress); parseErr == nil && err == nil {
		asked := *parsed
		asked.Scheme = "https"
		if net.ParseIP(host) != nil {
			transport.DialContext = dialInstead(parsed.Host, c.config.DialAddress)
		} else if via, _ := proxy(&http.Request{Method: http.MethodGet, URL: &asked, Host: asked.Host, Header: http.Header{}}); via == nil {
			// No verified address from the server: the one the name last verified at, as every other dial to it.
			transport.DialTLSContext = httptransport.CachedDialTLS((&net.Dialer{}).DialContext, direct)
		}
	}
	ws, response, err := websocket.Dial(directCtx, c.config.URL, &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}, Subprotocols: []string{WSSSubprotocol}, CompressionMode: websocket.CompressionDisabled})
	transport.CloseIdleConnections()
	if inspected.Load() {
		noteTLSInspection(c.config.URL, c.config.Tunnel != nil)
	}
	if err == nil || parseErr != nil || !c.config.secondWay() || response != nil || ctx.Err() != nil || rememberRefusal(classifyWSS(err)) {
		return ws, response, err
	}
	return c.dialPublic(ctx, parsed, proxy)
}

// dialInstead dials instead where named is asked for; any other address is a proxy's.
func dialInstead(named, instead string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == named {
			address = instead
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
}

// dialPublic opens the WebSocket on public 443: through the carrier tunnel, or at the node's own public port.
func (c *WSSClient) dialPublic(ctx context.Context, relay *url.URL, proxy func(*http.Request) (*url.URL, error)) (*websocket.Conn, *http.Response, error) {
	tunnelCtx, cancel := context.WithTimeout(ctx, tunnelTimeout)
	defer cancel()
	target := *relay
	tunnel := &http.Transport{TLSClientConfig: c.config.TLS.Clone(), ForceAttemptHTTP2: false}
	if c.config.Tunnel != nil {
		tunnel.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.config.Tunnel(ctx) // no proxy here: the tunnel's outer leg takes the client's proxy itself
		}
	} else {
		port := strconv.Itoa(c.config.PublicPort)
		target.Host = net.JoinHostPort(relay.Hostname(), port)
		dial := target.Host
		if host, _, err := net.SplitHostPort(c.config.DialAddress); err == nil {
			dial = net.JoinHostPort(host, port)
		}
		tunnel.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialPublicTLS(ctx, c.config.TLS, target.Host, dial, proxy)
		}
	}
	defer tunnel.CloseIdleConnections()
	return websocket.Dial(tunnelCtx, target.String(), &websocket.DialOptions{HTTPClient: &http.Client{Transport: tunnel}, Subprotocols: []string{WSSSubprotocol}, CompressionMode: websocket.CompressionDisabled})
}

// verifiesUnderSystemRoots reports whether a chain that failed the relay's pin is publicly trusted for its name:
// something on the path (a company's TLS inspection) answered for the relay. It only explains the failure; the pin
// still refuses the chain.
func verifiesUnderSystemRoots(state tls.ConnectionState, name string) bool {
	if len(state.PeerCertificates) == 0 || name == "" {
		return false
	}
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: name, Intermediates: intermediates, Roots: inspectionRoots})
	return err == nil
}

// inspectionRoots are the roots an inspected chain is checked against: nil, the system's. Tests set their own.
var inspectionRoots *x509.CertPool

var lastInspectionLog atomic.Int64

// noteTLSInspection logs a detected TLS inspection at most once a minute: every reconnect meets it again.
func noteTLSInspection(relayURL string, tunnel bool) {
	now := time.Now().UnixNano()
	last := lastInspectionLog.Load()
	if now-last < int64(time.Minute) || !lastInspectionLog.CompareAndSwap(last, now) {
		return
	}
	if tunnel {
		diagnosticlog.TryWarn("TLS inspection detected; using the HTTPS tunnel", "relay", relayURL)
		return
	}
	diagnosticlog.TryWarn("TLS inspection detected; this relay has no HTTPS tunnel", "relay", relayURL)
}

func (c *WSSClient) Connect(ctx context.Context) error { _, err := c.ensure(ctx); return err }
func (c *WSSClient) Disconnect() error {
	if err := acquireConnect(context.Background(), c.ctx, c.connectGate); err != nil {
		return err
	}
	defer releaseConnect(c.connectGate)
	return c.disconnect()
}

func (c *WSSClient) disconnect() error {
	c.observed.Store(nil)
	c.mu.Lock()
	cc := c.current
	c.current = nil
	c.mu.Unlock()
	if cc == nil {
		return nil
	}
	cc.cancel()
	err := cc.ws.Close(websocket.StatusNormalClosure, "relay disconnected")
	cc.workers.Wait()
	return err
}

func (c *WSSClient) Close() error {
	c.cancel()
	c.connectGate <- struct{}{}
	defer releaseConnect(c.connectGate)
	return c.disconnect()
}
func (cc *wssClientConn) frame(kind byte, b []byte) error {
	if kind == frameAuth {
		kind, b = authFrame(b, cc.namespace, cc.generationDisco)
	}
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	_ = cc.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := writeFrame(cc.conn, kind, b)
	if err != nil {
		cc.cancel() // a failed or partial frame ends the stream; Connected must say so now
	}
	return classifyWSS(err)
}
func (c *WSSClient) Send(k key.NodePublic, b []byte) error {
	if len(b) == 0 || len(b) > MaxPacket {
		return ErrProtocol
	}
	cc, err := c.ensure(c.ctx)
	if err != nil {
		return err
	}
	return cc.frame(framePacket, encodeControl(packetTo(k, b, false, c.config.PeerProcess)))
}
func (c *WSSClient) SendControl(k key.NodePublic, b []byte) error {
	if len(b) == 0 || len(b) > MaxPacket {
		return ErrProtocol
	}
	cc, err := c.ensure(c.ctx)
	if err != nil {
		return err
	}
	return cc.frame(frameControl, encodeControl(packetTo(k, b, true, c.config.PeerProcess)))
}
func (c *WSSClient) RecvDetail() (derp.ReceivedMessage, int, error) {
	cc, err := c.ensure(c.ctx)
	if err != nil {
		return nil, 0, err
	}
	if p, ok := accepted(cc.receive, c.config.Accept, c.ctx.Done(), cc.ctx.Done()); ok {
		return derp.ReceivedPacket{Source: p.peer, Data: p.data}, cc.generation, nil
	}
	if c.ctx.Err() != nil {
		return nil, cc.generation, ErrClosed
	}
	cc.errMu.Lock()
	ended := cc.err
	cc.errMu.Unlock()
	if ended == nil {
		ended = classifyWSS(context.Cause(cc.ctx))
	}
	if rememberRefusal(ended) {
		c.mu.Lock()
		if c.refusal == nil {
			c.refusal, c.refusedToken = ended, cc.token
		}
		c.mu.Unlock()
	}
	return nil, cc.generation, ended
}
func (*WSSClient) NotePreferred(bool) {}
func (c *WSSClient) SendPong(data [8]byte) error {
	cc, e := c.ensure(c.ctx)
	if e != nil {
		return e
	}
	return cc.frame(framePong, data[:])
}
func (c *WSSClient) LocalAddr() (netip.AddrPort, error) {
	cc := c.observed.Load()
	if cc == nil || cc.ctx.Err() != nil {
		return netip.AddrPort{}, ErrClosed
	}
	return netip.AddrPort{}, nil
}

// Connected reports whether c holds a WebSocket connection that has not ended.
func (c *WSSClient) Connected() bool {
	cc := c.observed.Load() // not c.mu: ensure holds it across a dial
	return c.ctx.Err() == nil && cc != nil && cc.ctx.Err() == nil
}

func (c *WSSClient) Ping(ctx context.Context) error {
	cc, e := c.ensure(ctx)
	if e != nil {
		return e
	}
	var id [8]byte
	if _, e = rand.Read(id[:]); e != nil {
		return e
	}
	done := make(chan struct{})
	cc.pingMu.Lock()
	if len(cc.pings) >= 8 {
		cc.pingMu.Unlock()
		return ErrOverload
	}
	cc.pings[id] = done
	cc.pingMu.Unlock()
	defer func() { cc.pingMu.Lock(); delete(cc.pings, id); cc.pingMu.Unlock() }()
	if e = cc.frame(framePing, id[:]); e != nil {
		return e
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-cc.ctx.Done():
		return classifyWSS(context.Cause(cc.ctx))
	case <-done:
		return nil
	}
}
func (c *WSSClient) read(cc *wssClientConn) {
	defer safego.Report()
	defer cc.workers.Done()
	var final error
	defer func() { cc.errMu.Lock(); cc.err = classifyWSS(final); cc.errMu.Unlock(); cc.cancel() }()
	for {
		kind, b, e := readFrame(cc.conn)
		if e != nil {
			final = e
			return
		}
		switch kind {
		case frameControl, framePacket:
			p, e := decodeControl(b)
			if e != nil {
				final = ErrProtocol
				return
			}
			p.control = kind == frameControl
			select {
			case cc.receive <- p:
			case <-cc.ctx.Done():
				return
			}
		case frameOutdated:
			if len(b) != 8 {
				final = ErrProtocol
				return
			}
			if c.config.Outdated != nil {
				c.config.Outdated(binary.BigEndian.Uint64(b))
			}
		case frameGone:
			peer, process, e := decodeGone(b)
			if e != nil {
				final = e
				return
			}
			if c.config.Gone != nil {
				c.config.Gone(peer, process)
			}
		case framePong:
			if len(b) != 8 {
				final = ErrProtocol
				return
			}
			var id [8]byte
			copy(id[:], b)
			cc.pingMu.Lock()
			if done := cc.pings[id]; done != nil {
				close(done)
				delete(cc.pings, id)
			}
			cc.pingMu.Unlock()
		default:
			final = ErrProtocol
			return
		}
	}
}
func (c *WSSClient) refresh(cc *wssClientConn) {
	defer safego.Report()
	defer cc.workers.Done()
	credential := c.config.RenewCredential
	if credential == nil {
		credential = c.config.Credential
	}
	watchCarrierAuthority(cc.ctx, credential, cc.authorize, cc.cancel)
}

func (cc *wssClientConn) authorize(token string) error {
	parts, err := grantParts(token)
	if err != nil {
		return err
	}
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	cc.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err = authorizeError(writeAuthRequest(cc.conn, parts, cc.namespace, cc.generationDisco))
	if errors.Is(err, errAuthorizeTransport) {
		cc.cancel() // as Client.authorize: Connected drops now and the next send redials
	}
	return err
}
