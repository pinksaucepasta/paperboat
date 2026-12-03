package derpquic

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/net/wsconn"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=wss-fallback-carrier-client
	"tailscale.com/types/key"
)

type WSSClientConfig struct {
	URL             string
	DialAddress     string // host:port a direct connection to URL's host dials instead (its verified address); "" looks it up
	TLS             *tls.Config
	Credential      func(context.Context) (string, error)
	RenewCredential func(context.Context) (string, error) // nil uses Credential for live renewals
	Namespace       [32]byte
	GenerationDisco key.DiscoPublic
	Proxy           func(*http.Request) (*url.URL, error)
}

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
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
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
	proxy := c.config.Proxy
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	transport := &http.Transport{Proxy: proxy, TLSClientConfig: c.config.TLS.Clone(), ForceAttemptHTTP2: false}
	if parsed, err := url.Parse(c.config.URL); err == nil && c.config.DialAddress != "" {
		named := parsed.Host
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == named { // not a proxy's address
				address = c.config.DialAddress
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}
	}
	defer transport.CloseIdleConnections()
	ws, response, err := websocket.Dial(dialCtx, c.config.URL, &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}, Subprotocols: []string{WSSSubprotocol}, CompressionMode: websocket.CompressionDisabled})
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
	return cc.frame(framePacket, encodeControl(packet{peer: k, data: b}))
}
func (c *WSSClient) SendControl(k key.NodePublic, b []byte) error {
	if len(b) == 0 || len(b) > MaxPacket {
		return ErrProtocol
	}
	cc, err := c.ensure(c.ctx)
	if err != nil {
		return err
	}
	return cc.frame(frameControl, encodeControl(packet{peer: k, data: b, control: true}))
}
func (c *WSSClient) RecvDetail() (derp.ReceivedMessage, int, error) {
	cc, err := c.ensure(c.ctx)
	if err != nil {
		return nil, 0, err
	}
	select {
	case <-c.ctx.Done():
		return nil, cc.generation, ErrClosed
	case <-cc.ctx.Done():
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
	case p := <-cc.receive:
		return derp.ReceivedPacket{Source: p.peer, Data: p.data}, cc.generation, nil
	}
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
