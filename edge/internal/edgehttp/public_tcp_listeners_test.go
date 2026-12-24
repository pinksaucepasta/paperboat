package edgehttp

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

type publicTCPAuthorityFixture struct {
	mu        sync.Mutex
	decisions []connectorprotocol.IngressDecision
}

func TestPublicTCPListenersBindBeforeReadyObservation(t *testing.T) {
	retryOnPortInUse(t, 1, func(ports []uint16) error { return publicTCPBindBeforeReady(t, int(ports[0])) })
}

// publicTCPBindBeforeReady returns the node's bind error so the caller can retry with another port.
func publicTCPBindBeforeReady(t *testing.T, port int) error {
	authority := &publicTCPAuthorityFixture{}
	routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Start(t.Context()); err != nil {
		return err
	}
	defer manager.Shutdown(context.Background())
	rule := route.RouteRule{Kind: route.TunnelTCP, PublicTCPListenerID: "listener_1", PublicTCPPort: uint16(port)}
	if err = manager.PrepareTCPRoutes(t.Context(), []route.RouteRule{rule}); err != nil {
		return err
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	connection, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("listener was not bound before readiness: %v", err)
	}
	_ = connection.Close()
	authority.set(publicTCPListenerDecision(port, "listener_1"))
	if err = manager.reconcile(t.Context()); err != nil {
		return err
	}
	manager.mu.Lock()
	preparedUntil := manager.listeners["listener_1"].preparedUntil
	manager.mu.Unlock()
	if !preparedUntil.IsZero() {
		t.Fatal("authoritative decision did not adopt prepared listener")
	}
	return nil
}

func (f *publicTCPAuthorityFixture) SnapshotForHost(ctx context.Context, hostname string) ([]connectorprotocol.IngressDecision, error) {
	return testSnapshotForHost(ctx, f, hostname)
}

func (f *publicTCPAuthorityFixture) Snapshot(context.Context) ([]connectorprotocol.IngressDecision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]connectorprotocol.IngressDecision(nil), f.decisions...), nil
}
func (f *publicTCPAuthorityFixture) ResolveDecision(_ context.Context, d connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
	return d, nil
}

// testPort is a public port in the region the decisions of these tests come in on.
func testPort(port uint16) nodemesh.EntryPort { return nodemesh.EntryPort{Entry: "test", Port: port} }

func (f *publicTCPAuthorityFixture) set(d ...connectorprotocol.IngressDecision) {
	for i := range d {
		if b := &d[i].Binding; b.Entry == "" && (b.Protocol == "tcp" || b.Protocol == "udp") {
			b.Entry = "test"
		}
	}
	f.mu.Lock()
	f.decisions = d
	f.mu.Unlock()
}

func publicTCPListenerDecision(port int, listener string) connectorprotocol.IngressDecision {
	now := time.Now().UTC()
	return connectorprotocol.IngressDecision{Binding: connectorprotocol.IngressBinding{EnvironmentID: "environment_1", AccountID: "account_1", TunnelID: "tunnel_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetID: "route_1", TargetGeneration: 1, HostID: "host_1", InstallationGeneration: 1, Audience: "public", ConnectionMethod: "edge", Protocol: "tcp", Hostname: "11111111-1111-4111-8111-111111111111.tunnels.example.test", OriginScheme: "tcp", OriginAddress: "127.0.0.1:5432", TLSVerification: "not_applicable", PublicationID: "route_1", PublicationGeneration: 1, ListenerID: listener, PublicPort: uint16(port), Entry: "test"}, DecisionID: "decision_1", PolicyGeneration: 1, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_12345678", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 1, ConfigGeneration: 1, AssignmentGeneration: 1, Action: "view", IssuedAt: now, ExpiresAt: now.Add(9 * time.Second)}
}

func TestPublicTCPListenersBindPersistAndWithdrawExactReservation(t *testing.T) {
	retryOnPortInUse(t, 1, func(ports []uint16) error { return publicTCPBindPersistAndWithdraw(t, int(ports[0])) })
}

// publicTCPBindPersistAndWithdraw returns the node's bind error so the caller can retry with another port.
func publicTCPBindPersistAndWithdraw(t *testing.T, port int) error {
	authority := &publicTCPAuthorityFixture{}
	authority.set(publicTCPListenerDecision(port, "listener_1"))
	routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(t.Context()); err != nil {
		return err
	}
	defer manager.Shutdown(context.Background())
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	connection, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("reserved listener not bound: %v", err)
	}
	_ = connection.Close()
	authority.set()
	if err := manager.reconcile(t.Context()); err != nil {
		return err
	}
	if connection, err = net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
		_ = connection.Close()
		t.Fatal("withdrawn listener still accepted a connection")
	}
	authority.set(publicTCPListenerDecision(port, "listener_2"))
	if err := manager.reconcile(t.Context()); err != nil {
		return err
	}
	manager.mu.Lock()
	_, old := manager.listeners["listener_1"]
	replacement := manager.listeners["listener_2"]
	manager.mu.Unlock()
	if old || replacement == nil {
		t.Fatalf("listener identity was not fenced: old=%v replacement=%v", old, replacement != nil)
	}
	return nil
}

func TestPublicTCPFatalAcceptWithdrawsOnlyItsIdentityAndRebinds(t *testing.T) {
	retryOnPortInUse(t, 1, func(ports []uint16) error { return publicTCPFatalAcceptRebinds(t, int(ports[0])) })
}

// publicTCPFatalAcceptRebinds returns the node's bind error so the caller can retry with another port.
func publicTCPFatalAcceptRebinds(t *testing.T, port int) error {
	authority := &publicTCPAuthorityFixture{}
	authority.set(publicTCPListenerDecision(port, "listener_1"))
	routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer routes.Close()
	type ctxKey struct{}
	reported := make(chan error, 4)
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour, OnFailure: func(ctx context.Context, phase string, cause error) {
		if phase == "public_tcp_listener" {
			if ctx.Value(ctxKey{}) != "borrowed" {
				t.Error("invocation context lost")
			}
			reported <- cause
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Start(context.WithValue(t.Context(), ctxKey{}, "borrowed")); err != nil {
		return err
	}
	defer manager.Shutdown(context.Background())
	manager.mu.Lock()
	first := manager.listeners["listener_1"]
	manager.mu.Unlock()
	if first == nil {
		t.Fatal("authorized listener missing")
	}
	_ = first.listener.Close()
	select {
	case cause := <-reported:
		if !errors.Is(cause, net.ErrClosed) {
			t.Fatalf("original accept cause lost: %v", cause)
		}
	case <-time.After(time.Second):
		t.Fatal("fatal accept unobserved")
	}
	<-first.done
	manager.mu.Lock()
	remaining := manager.listeners["listener_1"]
	manager.mu.Unlock()
	if remaining != nil {
		t.Fatal("dead listener retained")
	}
	if err = manager.reconcile(t.Context()); err != nil {
		return err
	}
	manager.mu.Lock()
	replacement := manager.listeners["listener_1"]
	manager.mu.Unlock()
	if replacement == nil || replacement == first {
		t.Fatal("authorized replacement missing")
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		t.Fatal("replacement unusable", err)
	}
	_ = conn.Close()
	// A delayed fatal exit must never erase a replacement already adopted under the same ID.
	staleDone := make(chan struct{})
	stale := &publicTCPListener{listener: first.listener, cancel: func() {}, done: staleDone}
	manager.streams.Add(1)
	go manager.accept(context.WithoutCancel(manager.ctx), stale)
	<-staleDone
	manager.mu.Lock()
	current := manager.listeners["listener_1"]
	manager.mu.Unlock()
	if current != replacement {
		t.Fatal("stale accept erased replacement")
	}
	return nil
}

func TestPublicTCPObservationKeepsMixedOperationalCause(t *testing.T) {
	observed := 0
	manager := &PublicTCPListeners{cfg: PublicTCPListenerConfig{OnFailure: func(context.Context, string, error) { observed++ }}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	manager.observe(ctx, "public_tcp_stream", errors.Join(context.Canceled, syscall.EIO))
	manager.observe(ctx, "public_tcp_stream", errors.Join(io.EOF, syscall.EIO))
	manager.observe(ctx, "public_tcp_stream", errors.Join(context.Canceled, io.EOF))
	if observed != 2 {
		t.Fatalf("observed=%d", observed)
	}
}

// drawnPublicPorts holds every port this test binary has drawn, so no two draws (or tests) share one.
var drawnPublicPorts sync.Map

// listenInPublicTCPRange returns a free loopback listener inside the public TCP range on a port not drawn before;
// an operating-system chosen port could fall outside it, where the listeners refuse to bind.
func listenInPublicTCPRange() (net.Listener, error) {
	err := errors.New("every port tried was already drawn")
	for range 200 {
		listener, listenErr := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(edgeports.PublicTCPMin+rand.IntN(edgeports.PublicTCPMax-edgeports.PublicTCPMin+1)))
		if listenErr != nil {
			err = listenErr
			continue
		}
		if _, drawn := drawnPublicPorts.LoadOrStore(listener.Addr().(*net.TCPAddr).Port, true); !drawn {
			return listener, nil
		}
		_ = listener.Close()
	}
	return nil, err
}

// retryOnPortInUse runs body with n distinct free public ports. The node under test binds them itself, so another
// process can take one between the draw and the bind; EADDRINUSE from body then reruns it with fresh ports (5 tries).
func retryOnPortInUse(t *testing.T, n int, body func(ports []uint16) error) {
	t.Helper()
	var err error
	for range 5 {
		ports := make([]uint16, n)
		for i := range ports {
			ports[i] = freePublicPort(t)
		}
		if err = body(ports); !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublicTCPListenersRefusePortsOutsideTheRange(t *testing.T) {
	var failures []error
	authority := &publicTCPAuthorityFixture{}
	routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour, OnFailure: func(_ context.Context, _ string, err error) { failures = append(failures, err) }})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown(context.Background())
	for _, port := range []int{edgeports.PublicTCPMin - 1, edgeports.PublicTCPMax + 1, 22} {
		if err = manager.PrepareTCPRoutes(t.Context(), []route.RouteRule{{Kind: route.TunnelTCP, PublicTCPListenerID: "listener_out", PublicTCPPort: uint16(port)}}); err == nil {
			t.Errorf("PrepareTCPRoutes bound port %d outside the range", port)
		}
		authority.set(publicTCPListenerDecision(port, "listener_out"))
		if err = manager.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	manager.mu.Lock()
	bound := len(manager.listeners)
	manager.mu.Unlock()
	if bound != 0 || len(failures) != 3 {
		t.Fatalf("listeners=%d failures=%d, want none bound and 3 reported", bound, len(failures))
	}
}

func testSnapshotForHost(ctx context.Context, authority PublicTCPAuthority, hostname string) ([]connectorprotocol.IngressDecision, error) {
	decisions, err := authority.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var matches []connectorprotocol.IngressDecision
	for _, decision := range decisions {
		if decision.Binding.Hostname == hostname {
			matches = append(matches, decision)
		}
	}
	return matches, nil
}

// Maintenance closes a public port and what is connected to it, and the port opens again afterwards.
func TestMaintenanceClosesPublicPorts(t *testing.T) {
	retryOnPortInUse(t, 1, func(ports []uint16) error {
		port := int(ports[0])
		authority := &publicTCPAuthorityFixture{}
		authority.set(publicTCPListenerDecision(port, "listener_1"))
		routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
		mode, err := maintenance.Open(filepath.Join(t.TempDir(), "maintenance"))
		if err != nil {
			t.Fatal(err)
		}
		manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour, Maintenance: mode})
		if err != nil {
			t.Fatal(err)
		}
		mode.OnChange(manager.Wake)
		open := make(chan struct{}, 1)
		manager.forward = func(ctx context.Context, conn net.Conn, _ connectorprotocol.IngressDecision, _ func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)) error {
			open <- struct{}{}
			<-ctx.Done()
			return conn.Close()
		}
		if err = manager.Start(t.Context()); err != nil {
			return err
		}
		defer manager.Shutdown(context.Background())
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		visitor, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			return err
		}
		defer visitor.Close()
		<-open
		mode.Answered(503, []byte(`{"error":{"code":"maintenance"}}`))
		_ = visitor.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err = visitor.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) || err == nil {
			t.Fatalf("an open connection stayed: %v", err)
		}
		if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			_ = conn.Close()
			t.Fatal("the port still accepts")
		}
		mode.Answered(200, nil)
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
				_ = conn.Close()
				return nil
			}
			if time.Now().After(end) {
				t.Fatal("the port did not open again")
			}
		}
	})
}

// Two listeners that claim one port, a listener with two ports and a port that cannot be opened cost only themselves.
func TestAConflictingPublicPortCostsOnlyItself(t *testing.T) {
	first := edgeports.PublicTCPMin
	authority := &publicTCPAuthorityFixture{}
	authority.set(publicTCPListenerDecision(first, "listener_held"), publicTCPListenerDecision(first+1, "listener_z"))
	routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	refuse := false
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour,
		Listen: func(string, string) (net.Listener, error) {
			if refuse {
				refuse = false
				return nil, syscall.EACCES
			}
			return net.Listen("tcp", "127.0.0.1:0")
		}})
	if err != nil {
		t.Fatal(err)
	}
	if err = manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown(context.Background())
	held := func() (ids []string) {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		return slices.Sorted(maps.Keys(manager.listeners))
	}
	if got := held(); !slices.Equal(got, []string{"listener_held", "listener_z"}) {
		t.Fatalf("listeners at the start: %v", got)
	}
	authority.set(publicTCPListenerDecision(first, "listener_held"), publicTCPListenerDecision(first+1, "listener_z"), publicTCPListenerDecision(first+1, "listener_a"),
		publicTCPListenerDecision(first+2, "listener_two"), publicTCPListenerDecision(first+3, "listener_two"), publicTCPListenerDecision(first+4, "listener_new"))
	if err = manager.reconcile(t.Context()); err == nil || !strings.Contains(err.Error(), "listener_a, listener_two, listener_z") {
		t.Fatalf("the conflict is not named: %v", err)
	}
	if got := held(); !slices.Equal(got, []string{"listener_held", "listener_new"}) {
		t.Fatalf("listeners next to the conflicts: %v", got)
	}
	authority.set(publicTCPListenerDecision(first, "listener_held"), publicTCPListenerDecision(first+1, "listener_b"), publicTCPListenerDecision(first+2, "listener_c"))
	refuse = true
	if err = manager.reconcile(t.Context()); !errors.Is(err, syscall.EACCES) {
		t.Fatalf("the port that cannot be opened is not named: %v", err)
	}
	if got := held(); len(got) != 2 {
		t.Fatalf("listeners next to a port that cannot be opened: %v", got)
	}
	if err = manager.reconcile(t.Context()); err != nil || len(held()) != 3 {
		t.Fatalf("listeners after the repair: %v, %v", held(), err)
	}
}
