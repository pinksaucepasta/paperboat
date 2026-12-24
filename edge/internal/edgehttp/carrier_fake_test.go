package edgehttp

// Test-only fake host carrier client. The production datacarrier client
// constructors were deleted as dead on the edge (only tests used them); this
// fake speaks the same live wire protocol (yamux plus the connectorprotocol
// StreamOpen preface) so edgehttp tests can still drive a real
// datacarrier.Server from the host side.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

type testCarrierStream struct {
	raw       *yamux.Stream
	Open      datacarrier.StreamOpen
	release   func()
	closeOnce sync.Once
}

func (s *testCarrierStream) Read(p []byte) (int, error)  { return s.raw.Read(p) }
func (s *testCarrierStream) Write(p []byte) (int, error) { return s.raw.Write(p) }
func (s *testCarrierStream) CloseWrite() error           { return s.raw.CloseWrite() }
func (s *testCarrierStream) StreamID() uint32            { return s.raw.StreamID() }
func (s *testCarrierStream) SetDeadline(t time.Time) error {
	return s.raw.SetDeadline(t)
}
func (s *testCarrierStream) SetReadDeadline(t time.Time) error  { return s.raw.SetReadDeadline(t) }
func (s *testCarrierStream) SetWriteDeadline(t time.Time) error { return s.raw.SetWriteDeadline(t) }
func (s *testCarrierStream) LocalAddr() net.Addr                { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (s *testCarrierStream) RemoteAddr() net.Addr               { return s.LocalAddr() }
func (s *testCarrierStream) Close() error {
	err := s.raw.Close()
	s.closeOnce.Do(func() {
		if s.release != nil {
			s.release()
		}
	})
	return err
}

type testAcceptResult struct {
	stream *testCarrierStream
	open   datacarrier.StreamOpen
	err    error
}

type testCarrierClient struct {
	ctx       context.Context
	cancel    context.CancelFunc
	session   *yamux.Session
	config    datacarrier.Config
	permits   chan struct{}
	accepted  chan testAcceptResult
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	active    atomic.Int64
	mu        sync.Mutex
	requests  map[string]struct{}
}

type testCarrierNetConn struct{ io.ReadWriteCloser }

func (c *testCarrierNetConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (c *testCarrierNetConn) RemoteAddr() net.Addr { return c.LocalAddr() }
func (c *testCarrierNetConn) SetDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return setter.SetDeadline(t)
	}
	return nil
}
func (c *testCarrierNetConn) SetReadDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return setter.SetReadDeadline(t)
	}
	return nil
}
func (c *testCarrierNetConn) SetWriteDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return setter.SetWriteDeadline(t)
	}
	return nil
}

func asTestCarrierNetConn(link io.ReadWriteCloser) net.Conn {
	if connection, ok := link.(net.Conn); ok {
		return connection
	}
	return &testCarrierNetConn{ReadWriteCloser: link}
}

func newTestCarrierClient(ctx context.Context, link io.ReadWriteCloser, config datacarrier.Config) (*testCarrierClient, error) {
	if ctx == nil || link == nil {
		return nil, datacarrier.ErrInvalidConfig
	}
	defaults := datacarrier.DefaultConfig()
	if config.MaximumStreams <= 0 {
		config.MaximumStreams = defaults.MaximumStreams
	}
	if config.AcceptBacklog <= 0 {
		config.AcceptBacklog = defaults.AcceptBacklog
	}
	if config.QueueDepth <= 0 {
		config.QueueDepth = defaults.QueueDepth
	}
	if config.StreamWindow == 0 {
		config.StreamWindow = defaults.StreamWindow
	}
	if config.KeepAliveInterval <= 0 {
		config.KeepAliveInterval = defaults.KeepAliveInterval
	}
	if config.ConnectionWriteLimit <= 0 {
		config.ConnectionWriteLimit = defaults.ConnectionWriteLimit
	}
	if config.StreamOpenLimit <= 0 {
		config.StreamOpenLimit = defaults.StreamOpenLimit
	}
	yamuxConfig := yamux.DefaultConfig()
	yamuxConfig.LogOutput = io.Discard
	yamuxConfig.AcceptBacklog = config.AcceptBacklog
	yamuxConfig.EnableKeepAlive = true
	yamuxConfig.KeepAliveInterval = config.KeepAliveInterval
	yamuxConfig.ConnectionWriteTimeout = config.ConnectionWriteLimit
	yamuxConfig.MaxStreamWindowSize = max(config.StreamWindow, connectorprotocol.DataCarrierMaxStreamWindow)
	yamuxConfig.InitialStreamWindowSize = config.StreamWindow
	yamuxConfig.MaxIncomingStreams = uint32(config.MaximumStreams)
	session, err := yamux.Client(asTestCarrierNetConn(link), yamuxConfig, nil)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	clientContext, cancel := context.WithCancel(ctx)
	client := &testCarrierClient{ctx: clientContext, cancel: cancel, session: session, config: config, permits: make(chan struct{}, config.MaximumStreams), accepted: make(chan testAcceptResult, config.QueueDepth), done: make(chan struct{}), requests: make(map[string]struct{})}
	go client.watch()
	go client.acceptLoop()
	return client, nil
}

func (c *testCarrierClient) watch() {
	select {
	case <-c.ctx.Done():
		c.shutdown(c.ctx.Err())
	case <-c.session.CloseChan():
		c.shutdown(datacarrier.ErrCarrierClosed)
	}
}

func (c *testCarrierClient) shutdown(err error) {
	c.closeOnce.Do(func() {
		c.closeErr = err
		close(c.done)
		c.cancel()
		_ = c.session.Close()
	})
}

func (c *testCarrierClient) closed() bool {
	if c == nil || c.done == nil {
		return true
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *testCarrierClient) releasePermit() {
	if !c.closed() {
		c.active.Add(-1)
	}
	select {
	case <-c.permits:
	default:
	}
}

func testCarrierIdentityMatches(identity datacarrier.Identity, open datacarrier.StreamOpen) bool {
	return open.AccountID == identity.AccountID && open.TunnelID == identity.TunnelID && open.ConnectorID == identity.ConnectorID && open.SessionID == identity.SessionID && open.ProcessGeneration == identity.ProcessGeneration && open.Generation == identity.Generation
}

func (c *testCarrierClient) authorize(ctx context.Context, open datacarrier.StreamOpen) error {
	if c.config.Authorize == nil {
		return nil
	}
	return c.config.Authorize.AuthorizeStream(ctx, c.config.Identity, open)
}

func (c *testCarrierClient) publish(result testAcceptResult) {
	select {
	case c.accepted <- result:
	case <-c.done:
		if result.stream != nil {
			_ = result.stream.Close()
		}
	}
}

func (c *testCarrierClient) reserveRequest(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.requests[key]; exists {
		return false
	}
	c.requests[key] = struct{}{}
	return true
}

func (c *testCarrierClient) releaseRequest(key string) {
	c.mu.Lock()
	delete(c.requests, key)
	c.mu.Unlock()
}

func (c *testCarrierClient) acceptLoop() {
	defer close(c.accepted)
	for {
		raw, err := c.session.AcceptStream()
		if err != nil {
			if !c.closed() {
				c.shutdown(err)
			}
			return
		}
		select {
		case c.permits <- struct{}{}:
			c.active.Add(1)
		default:
			_ = raw.Close()
			c.publish(testAcceptResult{err: datacarrier.ErrCarrierOverloaded})
			continue
		}
		admissionContext, cancel := context.WithTimeout(c.ctx, c.config.StreamOpenLimit)
		deadline := time.Now().Add(c.config.StreamOpenLimit)
		if err := raw.SetReadDeadline(deadline); err != nil {
			cancel()
			_ = raw.Close()
			c.releasePermit()
			c.publish(testAcceptResult{err: fmt.Errorf("%w: %w", datacarrier.ErrInvalidPreface, err)})
			continue
		}
		open, err := connectorprotocol.ReadStreamOpen(raw)
		_ = raw.SetReadDeadline(time.Time{})
		if err == nil && !testCarrierIdentityMatches(c.config.Identity, open) {
			err = datacarrier.ErrIdentityMismatch
		}
		if err == nil {
			if authErr := c.authorize(admissionContext, open); authErr != nil {
				err = fmt.Errorf("%w: %w", datacarrier.ErrRouteDenied, authErr)
			}
		}
		cancel()
		if err != nil {
			_ = raw.Close()
			c.releasePermit()
			c.publish(testAcceptResult{err: err})
			continue
		}
		key := open.SessionID + "\x00" + open.RequestID
		if !c.reserveRequest(key) {
			_ = raw.Close()
			c.releasePermit()
			c.publish(testAcceptResult{err: datacarrier.ErrRequestInUse})
			continue
		}
		stream := &testCarrierStream{raw: raw, Open: open, release: func() {
			c.releaseRequest(key)
			c.releasePermit()
		}}
		c.publish(testAcceptResult{stream: stream, open: open})
	}
}

func (c *testCarrierClient) AcceptStream(ctx context.Context) (*testCarrierStream, datacarrier.StreamOpen, error) {
	if c == nil || ctx == nil {
		return nil, datacarrier.StreamOpen{}, datacarrier.ErrInvalidConfig
	}
	if c.closed() {
		return nil, datacarrier.StreamOpen{}, datacarrier.ErrCarrierClosed
	}
	select {
	case result, ok := <-c.accepted:
		if !ok {
			return nil, datacarrier.StreamOpen{}, datacarrier.ErrCarrierClosed
		}
		return result.stream, result.open, result.err
	case <-c.done:
		return nil, datacarrier.StreamOpen{}, datacarrier.ErrCarrierClosed
	case <-ctx.Done():
		return nil, datacarrier.StreamOpen{}, ctx.Err()
	}
}

func (c *testCarrierClient) OpenStream(ctx context.Context, open datacarrier.StreamOpen) (*testCarrierStream, error) {
	if c == nil || ctx == nil {
		return nil, datacarrier.ErrInvalidConfig
	}
	if err := open.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", datacarrier.ErrInvalidPreface, err)
	}
	if !testCarrierIdentityMatches(c.config.Identity, open) {
		return nil, datacarrier.ErrIdentityMismatch
	}
	if err := c.authorize(ctx, open); err != nil {
		return nil, fmt.Errorf("%w: %w", datacarrier.ErrRouteDenied, err)
	}
	if c.closed() {
		return nil, datacarrier.ErrCarrierClosed
	}
	select {
	case c.permits <- struct{}{}:
		c.active.Add(1)
	case <-c.done:
		return nil, datacarrier.ErrCarrierClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return nil, datacarrier.ErrStreamLimit
	}
	raw, err := c.session.OpenStream(ctx)
	if err != nil {
		c.releasePermit()
		if c.closed() {
			return nil, datacarrier.ErrCarrierClosed
		}
		return nil, err
	}
	if c.config.StreamOpenLimit > 0 {
		_ = raw.SetWriteDeadline(time.Now().Add(c.config.StreamOpenLimit))
	}
	writeErr := connectorprotocol.WriteStreamOpen(raw, open)
	_ = raw.SetWriteDeadline(time.Time{})
	if writeErr != nil {
		_ = raw.Close()
		c.releasePermit()
		return nil, fmt.Errorf("%w: %w", datacarrier.ErrInvalidPreface, writeErr)
	}
	if err := ctx.Err(); err != nil {
		_ = raw.Close()
		c.releasePermit()
		return nil, err
	}
	if c.closed() {
		_ = raw.Close()
		return nil, datacarrier.ErrCarrierClosed
	}
	return &testCarrierStream{raw: raw, Open: open, release: c.releasePermit}, nil
}

func (c *testCarrierClient) Close() error {
	if c == nil {
		return nil
	}
	c.shutdown(nil)
	return c.closeErr
}

// serveTestHTTPStream is the test-side replacement for the deleted
// datacarrier.ServeHTTPStream: HTTP/1.1 and cleartext HTTP/2 on one stream.
func serveTestHTTPStream(ctx context.Context, stream io.ReadWriteCloser, handler http.Handler, maxHeaderBytes int, readHeaderTimeout time.Duration) error {
	if ctx == nil || stream == nil || handler == nil {
		return datacarrier.ErrInvalidConfig
	}
	connection := &testStreamConn{ReadWriteCloser: stream}
	listener := &testSingleConnListener{conn: connection, closed: make(chan struct{})}
	bridgeContext, cancel := context.WithCancel(ctx)
	defer cancel()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	handler = httpaccess.Wrap(httpaccess.Options{Server: "carrier_stream", HashHost: true}, handler)
	server := &http.Server{Handler: testHandlerWithContext(bridgeContext, handler), MaxHeaderBytes: maxHeaderBytes, ReadHeaderTimeout: readHeaderTimeout, Protocols: protocols, ConnState: func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			listener.Close()
		}
	}}
	go func() {
		<-bridgeContext.Done()
		listener.Close()
		_ = server.Close()
	}()
	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func testHandlerWithContext(ctx context.Context, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestContext, cancel := context.WithCancel(ctx)
		requestDone := make(chan struct{})
		go func() {
			select {
			case <-request.Context().Done():
				cancel()
			case <-requestContext.Done():
			case <-requestDone:
			}
		}()
		handler.ServeHTTP(writer, request.WithContext(requestContext))
		close(requestDone)
		cancel()
	})
}

type testStreamConn struct{ io.ReadWriteCloser }

func (c *testStreamConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (c *testStreamConn) RemoteAddr() net.Addr { return c.LocalAddr() }
func (c *testStreamConn) SetDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return setter.SetDeadline(t)
	}
	return nil
}
func (c *testStreamConn) SetReadDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return setter.SetReadDeadline(t)
	}
	return nil
}
func (c *testStreamConn) SetWriteDeadline(t time.Time) error {
	if setter, ok := c.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return setter.SetWriteDeadline(t)
	}
	return nil
}

type testSingleConnListener struct {
	conn      net.Conn
	mu        sync.Mutex
	accepted  bool
	closed    chan struct{}
	closeOnce sync.Once
}

func (l *testSingleConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.accepted {
		l.accepted = true
		l.mu.Unlock()
		return l.conn, nil
	}
	l.mu.Unlock()
	<-l.closed
	return nil, io.EOF
}

func (l *testSingleConnListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return l.conn.Close()
}

func (l *testSingleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

// entryFor is the deleted one-entry convenience wrapper over the live
// entriesFor selection, restored here as a test-only method.
func (r *DataCarrierRouteRegistry) entryFor(rule route.RouteRule, requestID string) (*dataCarrierRouteEntry, error) {
	entries, err := r.entriesFor(rule, requestID)
	if err != nil {
		return nil, err
	}
	return entries[0], nil
}

// newTestSharedTLSListener builds a shared TLS listener through the live
// unexported constructor (the exported NewSharedTLSListener wrapper was
// deleted as dead).
func newTestSharedTLSListener(t *testing.T, listener net.Listener, authority PublicTCPAuthority, routes *DataCarrierRouteRegistry, httpsHostname func(string) bool, infrastructureHostname string) *SharedTLSListener {
	t.Helper()
	return newSharedTLSListener(listener, authority, routes, httpsHostname, infrastructureHostname, nil, nil)
}

// newTestGenerationRegistry builds a route registry through the live options constructor.
func newTestGenerationRegistry(t testing.TB) *route.GenerationRegistry {
	t.Helper()
	registry, err := route.NewGenerationRegistryWithOptions(route.GenerationRegistryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// newSharedTLSListener is a listener that already runs.
func newSharedTLSListener(listener net.Listener, authority PublicTCPAuthority, routes *DataCarrierRouteRegistry, httpsHostname func(string) bool, infrastructureHostname string, admittedHTTPSHostname func(string) bool, observe func(context.Context, string, error)) *SharedTLSListener {
	l := prepareSharedTLSListener(listener, authority, routes, httpsHostname, infrastructureHostname, admittedHTTPSHostname, observe)
	go l.run()
	return l
}

// temporaryTunnel serves one temporary tunnel's route from server's carrier, as the edge does: the carrier registry holds
// the machine's replica of the route and the route registry matches its name.
func temporaryTunnel(t testing.TB, server *datacarrier.Server, hostname, access string, adjust ...func(*route.RouteRule)) (*DataCarrierRouteRegistry, *route.Registry, route.RouteRule) {
	t.Helper()
	id := server.Identity()
	routeID := tunnelv1.DefaultRouteID(id.TunnelID)
	rule := route.RouteRule{ID: routeID, RouteID: routeID, Target: routeID, Temporary: true, Kind: route.TunnelHTTPSWSS, Protocol: "http", Hostname: hostname, MatchType: route.MatchExact, PathPrefix: "/", AccessMode: access, ObservedState: "ready",
		AccountID: id.AccountID, HostID: id.HostID, TunnelID: id.TunnelID, ConnectorID: id.ConnectorID, ConnectorSessionID: id.SessionID, ConnectorProcessGeneration: id.ProcessGeneration, ConfigGeneration: id.Generation, Generation: 1,
		RouteGeneration: 1, AssignmentID: "assignment_1", AssignmentGeneration: 1, ConfigContentHash: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Node: "edge_1", EdgeProcessEpoch: "edge_epoch_1", EdgeFailureDomain: "region_01"}
	for _, change := range adjust {
		change(&rule)
	}
	carriers, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = carriers.Close() })
	if err := carriers.AttachReplica(server, "key", "thumb", replicaState(rule, id.Generation, rule.AssignmentID, "region_01", time.Millisecond, 8)); err != nil {
		t.Fatal(err)
	}
	routes := route.NewRegistry("runtime.example.test")
	t.Cleanup(func() { _ = routes.Close() })
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	return carriers, routes, rule
}
