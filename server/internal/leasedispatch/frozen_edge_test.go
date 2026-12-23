package leasedispatch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
)

// frozenEdge is a TCP edge in front of the machine. Once frozen it behaves like a `docker pause`d
// edge: sockets stay open and the kernel keeps accepting, but nothing is read or written any more.
type frozenEdge struct {
	listener net.Listener
	backend  string
	frozen   atomic.Bool
	release  chan struct{}
	accepted atomic.Int32
}

func startFrozenEdge(t *testing.T, ip, backend string) *frozenEdge {
	t.Helper()
	listener, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Skipf("listen on %s: %v", ip, err)
	}
	edge := &frozenEdge{listener: listener, backend: backend, release: make(chan struct{})}
	t.Cleanup(func() { close(edge.release); _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			edge.accepted.Add(1)
			go edge.serve(client)
		}
	}()
	return edge
}

func (e *frozenEdge) serve(client net.Conn) {
	defer client.Close()
	if e.frozen.Load() {
		<-e.release // a paused process never answers a new connection either
		return
	}
	upstream, err := net.Dial("tcp", e.backend)
	if err != nil {
		return
	}
	defer upstream.Close()
	pipe := func(dst, src net.Conn) {
		buffer := make([]byte, 32<<10)
		for {
			n, err := src.Read(buffer)
			if e.frozen.Load() {
				<-e.release
				return
			}
			if n > 0 {
				if _, werr := dst.Write(buffer[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go pipe(upstream, client)
	pipe(client, upstream)
}

func (e *frozenEdge) address() string { return e.listener.Addr().String() }

// trackedConn records when the transport closes a connection to an edge.
type trackedConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type frozenFixture struct {
	dispatcher *Dispatcher
	request    tunnellease.DispatchRequest
	edges      []*frozenEdge
	current    atomic.Pointer[[]runtimeattachment.EdgeCandidate]
	mu         sync.Mutex
	conns      map[string][]*trackedConn // edge address to dialled connections
	proto      atomic.Int32
	served     atomic.Int32
}

func newFrozenFixture(t *testing.T) *frozenFixture {
	t.Helper()
	request := testDispatchRequest()
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	f := &frozenFixture{request: request, conns: map[string][]*trackedConn{}}
	backend := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, incoming *http.Request) {
		_, _ = io.Copy(io.Discard, incoming.Body)
		f.proto.Store(int32(incoming.ProtoMajor))
		f.served.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
	}))
	backend.EnableHTTP2 = true
	backend.StartTLS()
	t.Cleanup(backend.Close)
	f.edges = []*frozenEdge{startFrozenEdge(t, "127.0.0.1", backend.Listener.Addr().String()), startFrozenEdge(t, "127.0.0.2", backend.Listener.Addr().String())}
	f.setEdges(0, 1)
	roots := x509.NewCertPool()
	roots.AddCert(backend.Certificate())
	transport := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"}}
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var failures error
		for _, edge := range frozenOrder(ctx, *f.current.Load()) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, edge.NodeID)
			if err != nil {
				failures = errors.Join(failures, err)
				continue
			}
			tracked := &trackedConn{Conn: conn, closed: make(chan struct{})}
			f.mu.Lock()
			f.conns[edge.NodeID] = append(f.conns[edge.NodeID], tracked)
			f.mu.Unlock()
			return tracked, nil
		}
		return nil, failures
	}
	frozenHealth(transport)
	t.Cleanup(transport.CloseIdleConnections)
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	prune := func(context.Context, string) (int, error) {
		closed := 0
		keep := map[string]bool{}
		for _, edge := range *f.current.Load() {
			keep[edge.NodeID] = true
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for address, conns := range f.conns {
			if !keep[address] {
				for _, conn := range conns {
					_ = conn.Close()
					closed++
				}
			}
		}
		return closed, nil
	}
	dispatcher, err := New(frozenConfig(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: "https://machine-1.runtime.example.test"}}, Signer: provider, Issuer: "issuer", Client: &http.Client{Transport: transport}, Timeout: 10 * time.Second, Now: func() time.Time { return now }}, prune))
	if err != nil {
		t.Fatal(err)
	}
	f.dispatcher = dispatcher
	return f
}

// setEdges sets what edges() returns now, best first. The candidate's NodeID carries the dial address.
func (f *frozenFixture) setEdges(indexes ...int) {
	var edges []runtimeattachment.EdgeCandidate
	for _, index := range indexes {
		address := f.edges[index].address()
		host, _, _ := net.SplitHostPort(address)
		edges = append(edges, runtimeattachment.EdgeCandidate{NodeID: address, Address: host})
	}
	f.current.Store(&edges)
}

func (f *frozenFixture) dispatch(t *testing.T, budget time.Duration) (time.Duration, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	started := time.Now()
	_, err := f.dispatcher.Dispatch(ctx, f.request)
	return time.Since(started), err
}

func (f *frozenFixture) connsTo(edge int) []*trackedConn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*trackedConn(nil), f.conns[f.edges[edge].address()]...)
}

// The 503 at canary-b: the pooled connection to a frozen edge is reused by every later dispatch to the
// same runtime host, each waits until its deadline, and nothing ever drops the connection, although
// the route's other edge is healthy. Fixed: the attempt on the frozen connection ends at its own
// bound, the connection is closed, and the same dispatch is delivered through the other edge.
func TestDispatchFrozenEdgeFailsOverToTheNextEdgeWithinBudget(t *testing.T) {
	f := newFrozenFixture(t)
	if _, err := f.dispatch(t, 5*time.Second); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if len(f.connsTo(0)) != 1 || len(f.connsTo(1)) != 0 {
		t.Fatalf("first dispatch did not use edge A alone: A=%d B=%d", len(f.connsTo(0)), len(f.connsTo(1)))
	}
	f.edges[0].frozen.Store(true)
	for i := 0; i < 3; i++ {
		spent, err := f.dispatch(t, 3*time.Second)
		if err != nil {
			t.Fatalf("dispatch %d after edge A froze: %v after %v (served=%d, B conns=%d)", i+2, err, spent, f.served.Load(), len(f.connsTo(1)))
		}
		if spent > 2*time.Second {
			t.Fatalf("dispatch %d took %v", i+2, spent)
		}
	}
	select {
	case <-f.connsTo(0)[0].closed:
	default:
		t.Fatal("the connection to the frozen edge was not closed")
	}
	if len(f.connsTo(1)) != 1 {
		t.Fatalf("edge B connections = %d, want one pooled connection reused", len(f.connsTo(1)))
	}
}

// Every attempt on a frozen edge is bounded: with only the frozen edge the dispatch fails within its
// budget, never past it.
func TestDispatchOnlyFrozenEdgeFailsWithinBudget(t *testing.T) {
	f := newFrozenFixture(t)
	f.setEdges(0)
	if _, err := f.dispatch(t, 5*time.Second); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	f.edges[0].frozen.Store(true)
	spent, err := f.dispatch(t, 3*time.Second)
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || !dispatchErr.Uncertain {
		t.Fatalf("err = %v, want an uncertain dispatch error", err)
	}
	if spent > 3*time.Second {
		t.Fatalf("dispatch took %v, past its budget", spent)
	}
	select {
	case <-f.connsTo(0)[0].closed:
	default:
		t.Fatal("the connection to the frozen edge was not closed")
	}
}

// A pooled connection to a frozen edge is closed by its health check even with no request on it.
func TestFrozenEdgeIdleConnectionIsClosedByHealthCheck(t *testing.T) {
	f := newFrozenFixture(t)
	if _, err := f.dispatch(t, 5*time.Second); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	if f.proto.Load() != 2 {
		t.Fatalf("edge protocol = HTTP/%d, want HTTP/2 like production", f.proto.Load())
	}
	f.edges[0].frozen.Store(true)
	select {
	case <-f.connsTo(0)[0].closed:
	case <-time.After(12 * time.Second):
		t.Fatal("idle connection to the frozen edge still open after 12 s")
	}
}

// A connection to an edge that left edges() (removed or draining) is never reused.
func TestDispatchDoesNotReuseConnectionToAnEdgeNoLongerServingTheRoute(t *testing.T) {
	f := newFrozenFixture(t)
	if _, err := f.dispatch(t, 5*time.Second); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	f.setEdges(1)
	if _, err := f.dispatch(t, 5*time.Second); err != nil {
		t.Fatalf("dispatch after the route moved: %v", err)
	}
	if len(f.connsTo(1)) != 1 {
		t.Fatalf("edge B connections = %d, want the dispatch delivered through B", len(f.connsTo(1)))
	}
	select {
	case <-f.connsTo(0)[0].closed:
	default:
		t.Fatal("the connection to the removed edge is still open")
	}
}
