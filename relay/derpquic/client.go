package derpquic

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/quicdial"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/quic-go/quic-go"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=quic-derp-carrier-client
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=quic-derp-carrier-client
	"tailscale.com/types/key"
)

type ClientConfig struct {
	Address         string
	TLS             *tls.Config
	Credential      func(context.Context) (string, error)
	RenewCredential func(context.Context) (string, error) // nil uses Credential for live renewals
	Namespace       [32]byte
	GenerationDisco key.DiscoPublic
	Process         Process // the process this client is of; zero when its key never has two
	// PeerProcess, when set, is the process of peer that b, a packet to it, is for; nil is always NewestProcess.
	PeerProcess func(peer key.NodePublic, b []byte) Process
	// Accept, when set, reports whether to pass on b, which this process of peer sent; nil is always.
	Accept func(peer key.NodePublic, process Process, b []byte) bool
	// Gone, when set, is called when a peer's process that packets went to is connected nowhere; it must not block.
	Gone func(peer key.NodePublic, process Process)
	// Outdated, when set, is called when a peer's grant is newer than this client's of the generation; it must not block.
	Outdated func(generation uint64)
}
type Client struct {
	config       ClientConfig
	ctx          context.Context
	cancel       context.CancelFunc
	connectGate  chan struct{}
	mu           sync.Mutex
	current      *clientConn
	observed     atomic.Pointer[clientConn]
	generation   int
	refusal      error
	refusedToken string // the credential the relay refused
}
type clientConn struct {
	conn            *quic.Conn
	stream          *quic.Stream
	writeMu         sync.Mutex
	receive         chan packet
	sequence        atomic.Uint64
	generation      int
	namespace       [32]byte
	generationDisco key.DiscoPublic
	token           string // the credential this connection was admitted with
	pingMu          sync.Mutex
	pings           map[[8]byte]chan struct{}
	workers         sync.WaitGroup
}

// packetTo is b for the peer k, naming the process of it that is meant.
func packetTo(k key.NodePublic, b []byte, control bool, process func(key.NodePublic, []byte) Process) packet {
	p := packet{peer: k, data: b, control: control}
	if process != nil {
		p.process = process(k, b)
	}
	return p
}

// accepted waits for the next packet to pass on; false when done or conn ended first.
func accepted(receive <-chan packet, accept func(key.NodePublic, Process, []byte) bool, done, conn <-chan struct{}) (packet, bool) {
	for {
		select {
		case <-done:
			return packet{}, false
		case <-conn:
			return packet{}, false
		case p := <-receive:
			if accept == nil || accept(p.peer, p.process, p.data) {
				return p, true
			}
		}
	}
}

func NewClient(config ClientConfig) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{config: config, ctx: ctx, cancel: cancel, connectGate: make(chan struct{}, 1)}
}
func classify(err error) error {
	var app *quic.ApplicationError
	if errors.As(err, &app) {
		switch app.ErrorCode {
		case 1:
			return retainDecision(ErrAdmission, err)
		case 2:
			return retainDecision(ErrProtocol, err)
		case 3:
			return retainDecision(ErrOverload, err)
		case 4:
			return retainDecision(ErrExpired, err)
		case 5:
			return retainDecision(ErrDraining, err)
		}
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return retainDecision(ErrAdmission, err)
	}
	return err
}
func (c *Client) ensure(ctx context.Context) (*clientConn, error) {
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
		if old.conn.Context().Err() == nil {
			return old, nil
		}
		err := classify(context.Cause(old.conn.Context()))
		old.workers.Wait()
		c.current = nil
		c.observed.Store(nil)
		if rememberRefusal(err) {
			c.refusal, c.refusedToken = err, old.token
			return nil, err
		}
	}
	if c.config.TLS == nil || c.config.TLS.InsecureSkipVerify && c.config.TLS.VerifyConnection == nil && c.config.TLS.VerifyPeerCertificate == nil || len(c.config.TLS.Certificates) != 1 || c.config.Credential == nil || c.config.Address == "" {
		c.refusal = ErrAdmission
		return nil, c.refusal
	}
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	token, err := c.config.Credential(dialCtx)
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
	parts, err := grantParts(token)
	if err != nil {
		return nil, err
	}
	config := c.config.TLS.Clone()
	config.NextProtos = []string{ALPN}
	config.MinVersion = tls.VersionTLS13
	conn, err := quicdial.Dial(dialCtx, c.config.Address, config, quicConfig(), false)
	if err != nil {
		err = classify(err)
		if rememberRefusal(err) {
			c.refusal, c.refusedToken = err, token
		}
		return nil, err
	}
	fail := func(err error) (*clientConn, error) {
		conn.CloseWithError(0, "relay setup failed")
		err = classify(err)
		if rememberRefusal(err) {
			c.refusal, c.refusedToken = err, token
		}
		return nil, err
	}
	stream, err := conn.OpenStreamSync(dialCtx)
	if err != nil {
		return fail(err)
	}
	stream.SetDeadline(time.Now().Add(5 * time.Second))
	if err = writeProcess(stream, c.config.Process); err != nil {
		return fail(err)
	}
	if err = writeAuthRequest(stream, parts, c.config.Namespace, c.config.GenerationDisco); err != nil {
		return fail(err)
	}
	kind, b, err := readFrame(stream)
	if err != nil {
		return fail(err)
	}
	if kind != frameReady || len(b) != 0 {
		return fail(ErrProtocol)
	}

	stream.SetDeadline(time.Time{})
	c.generation++
	cc := &clientConn{token: token, namespace: c.config.Namespace, generationDisco: c.config.GenerationDisco, conn: conn, stream: stream, receive: make(chan packet, receiveDepth), generation: c.generation, pings: make(map[[8]byte]chan struct{})}
	c.current = cc
	c.observed.Store(cc)
	cc.workers.Add(3)
	go c.readControl(cc)
	go c.readData(cc)
	go c.refresh(cc)
	return cc, nil
}
func (c *Client) Connect(ctx context.Context) error { _, err := c.ensure(ctx); return err }
func (c *Client) Disconnect() error {
	if err := acquireConnect(context.Background(), c.ctx, c.connectGate); err != nil {
		return err
	}
	defer releaseConnect(c.connectGate)
	return c.disconnect()
}

func (c *Client) disconnect() error {
	c.observed.Store(nil)
	c.mu.Lock()
	cc := c.current
	c.current = nil
	c.mu.Unlock()
	if cc == nil {
		return nil
	}
	err := cc.conn.CloseWithError(0, "relay disconnected")
	cc.workers.Wait()
	return err
}

func (c *Client) Close() error {
	c.cancel()
	c.connectGate <- struct{}{}
	defer releaseConnect(c.connectGate)
	return c.disconnect()
}
func (cc *clientConn) frame(kind byte, b []byte) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	cc.stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return cc.streamWrite(kind, b)
}
func (cc *clientConn) streamWrite(kind byte, b []byte) error {
	if kind == frameAuth {
		kind, b = authFrame(b, cc.namespace, cc.generationDisco)
	}
	err := writeFrame(cc.stream, kind, b)
	if err != nil {
		cc.conn.CloseWithError(0, "relay control failed")
	}
	return classify(err)
}
func (c *Client) Send(k key.NodePublic, b []byte) error {
	if len(b) == 0 || len(b) > MaxPacket {
		return ErrProtocol
	}
	cc, e := c.ensure(c.ctx)
	if e != nil {
		return e
	}
	return classify(sendPacket(cc.conn, &cc.sequence, packetTo(k, b, false, c.config.PeerProcess)))
}
func (c *Client) SendControl(k key.NodePublic, b []byte) error {
	if len(b) == 0 || len(b) > MaxPacket {
		return ErrProtocol
	}
	cc, e := c.ensure(c.ctx)
	if e != nil {
		return e
	}
	return cc.frame(frameControl, encodeControl(packetTo(k, b, true, c.config.PeerProcess)))
}
func (c *Client) RecvDetail() (derp.ReceivedMessage, int, error) {
	cc, e := c.ensure(c.ctx)
	if e != nil {
		return nil, 0, e
	}
	p, ok := accepted(cc.receive, c.config.Accept, c.ctx.Done(), cc.conn.Context().Done())
	if !ok && c.ctx.Err() != nil {
		return nil, cc.generation, ErrClosed
	}
	if cc.conn.Context().Err() != nil {
		return nil, cc.generation, classify(context.Cause(cc.conn.Context()))
	}
	return derp.ReceivedPacket{Source: p.peer, Data: p.data}, cc.generation, nil
}
func (c *Client) NotePreferred(bool) {} // Each selected regional carrier has one authenticated connection.
func (c *Client) SendPong(data [8]byte) error {
	cc, e := c.ensure(c.ctx)
	if e != nil {
		return e
	}
	return cc.frame(framePong, data[:])
}
func (c *Client) LocalAddr() (netip.AddrPort, error) {
	cc := c.observed.Load()
	if cc == nil || cc.conn.Context().Err() != nil {
		return netip.AddrPort{}, ErrClosed
	}
	return netip.ParseAddrPort(cc.conn.LocalAddr().String())
}

// Connected reports whether c holds a QUIC connection that has not ended.
func (c *Client) Connected() bool {
	cc := c.observed.Load() // not c.mu: ensure holds it across a dial
	return c.ctx.Err() == nil && cc != nil && cc.conn.Context().Err() == nil
}

func (c *Client) Ping(ctx context.Context) error {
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
	case <-cc.conn.Context().Done():
		return classify(context.Cause(cc.conn.Context()))
	case <-done:
		return nil
	}
}
func (c *Client) readControl(cc *clientConn) {
	defer safego.Report()
	defer cc.workers.Done()
	defer cc.conn.CloseWithError(0, "relay control ended")
	for {
		kind, b, e := readFrame(cc.stream)
		if e != nil {
			return
		}
		switch kind {
		case frameControl:
			p, e := decodeControl(b)
			if e != nil {
				cc.conn.CloseWithError(2, "invalid relay control")
				return
			}
			select {
			case cc.receive <- p:
			case <-cc.conn.Context().Done():
				return
			}
		case frameOutdated:
			if len(b) != 8 {
				cc.conn.CloseWithError(2, "invalid relay frame")
				return
			}
			if c.config.Outdated != nil {
				c.config.Outdated(binary.BigEndian.Uint64(b))
			}
		case frameGone:
			peer, process, e := decodeGone(b)
			if e != nil {
				cc.conn.CloseWithError(2, "invalid relay frame")
				return
			}
			if c.config.Gone != nil {
				c.config.Gone(peer, process)
			}
		case framePong:
			if len(b) != 8 {
				cc.conn.CloseWithError(2, "invalid relay pong")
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
			cc.conn.CloseWithError(2, "invalid relay frame")
			return
		}
	}
}
func (c *Client) readData(cc *clientConn) {
	defer safego.Report()
	defer cc.workers.Done()
	defer cc.conn.CloseWithError(0, "relay data ended")
	var r reassembler
	for {
		b, e := cc.conn.ReceiveDatagram(cc.conn.Context())
		if e != nil {
			return
		}
		p, ok, e := r.accept(b, time.Now(), nil)
		if e != nil {
			cc.conn.CloseWithError(2, "invalid relay datagram")
			return
		}
		if ok {
			select {
			case cc.receive <- p:
			default:
			}
		}
	}
}
func (c *Client) refresh(cc *clientConn) {
	defer safego.Report()
	defer cc.workers.Done()
	credential := c.config.RenewCredential
	if credential == nil {
		credential = c.config.Credential
	}
	watchCarrierAuthority(cc.conn.Context(), credential, cc.authorize, func() {
		cc.conn.CloseWithError(quic.ApplicationErrorCode(ErrAdmission.Code), "relay authority revoked")
	})
}

func (cc *clientConn) authorize(token string) error {
	parts, err := grantParts(token)
	if err != nil {
		return err
	}
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	cc.stream.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err = authorizeError(writeAuthRequest(cc.stream, parts, cc.namespace, cc.generationDisco))
	if errors.Is(err, errAuthorizeTransport) {
		// A failed or partial control write ends the stream: close now (code 0, no latch) so Connected drops and
		// the next send redials, instead of a first handshake trusting this conn until the 45 s idle timeout.
		cc.conn.CloseWithError(0, "relay control write failed")
	}
	return err
}
