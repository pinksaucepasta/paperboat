package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (c remoteConn) RemoteAddr() net.Addr { return c.remote }

type queuedListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *queuedListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *queuedListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *queuedListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// sharedTCPFixture serves one raw TCP publication whose forwards block until the test ends.
func sharedTCPFixture(t *testing.T) (queue func(source string) net.Conn, forwarded *atomic.Int32) {
	t.Helper()
	authority := &publicTCPAuthorityFixture{}
	authority.set(publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1"))
	routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	listener := &queuedListener{conns: make(chan net.Conn, 4096), closed: make(chan struct{})}
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour,
		Listen: func(string, string) (net.Listener, error) { return listener, nil }})
	if err != nil {
		t.Fatal(err)
	}
	forwarded = new(atomic.Int32)
	release := make(chan struct{})
	manager.forward = func(_ context.Context, c net.Conn, _ connectorprotocol.IngressDecision, _ func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)) error {
		forwarded.Add(1)
		<-release
		return c.Close()
	}
	if err = manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(release); manager.Shutdown(context.Background()) })
	return func(source string) net.Conn {
		client, server := net.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		listener.conns <- remoteConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(source), Port: 40000}}
		return client
	}, forwarded
}

func shed(t *testing.T, client net.Conn) bool {
	t.Helper()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, err := client.Read(make([]byte, 1))
	return err != nil && !isTimeout(err)
}

func isTimeout(err error) bool { n, ok := err.(net.Error); return ok && n.Timeout() }

func waitForwarded(t *testing.T, n *atomic.Int32, want int32) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); n.Load() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("forwarded %d connections, want %d", n.Load(), want)
		}
	}
}

func TestPublicTCPSourceAddressCannotHoldMoreThanItsShare(t *testing.T) {
	queue, forwarded := sharedTCPFixture(t)
	for range addrlimit.Streams {
		queue("203.0.113.7")
	}
	waitForwarded(t, forwarded, addrlimit.Streams)
	if !shed(t, queue("203.0.113.7")) {
		t.Fatal("a connection past one address's share was served")
	}
	queue("203.0.113.8")
	waitForwarded(t, forwarded, addrlimit.Streams+1)
}

// A popular service holds far more than 1,024 connections: no publication-wide cap sheds its visitors.
func TestPublicTCPPublicationIsNotCapped(t *testing.T) {
	queue, forwarded := sharedTCPFixture(t)
	const visitors = 1500
	for i := range visitors {
		queue(fmt.Sprintf("10.%d.%d.1", i/250, i%250))
	}
	waitForwarded(t, forwarded, visitors)
}

// visitAfterReconcile starts one public TCP listener holding held, lets change alter the authority after the listener
// took its copy, then delivers one visitor and returns what forward got.
func visitAfterReconcile(t *testing.T, held connectorprotocol.IngressDecision, change func(*publicTCPAuthorityFixture), forward func(*PublicTCPListeners, net.Conn, connectorprotocol.IngressDecision) error) error {
	t.Helper()
	authority := &publicTCPAuthorityFixture{}
	authority.set(held)
	routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { routes.Close() })
	listener := &queuedListener{conns: make(chan net.Conn, 1), closed: make(chan struct{})}
	manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", Authority: authority, Routes: routes, Interval: time.Hour,
		Listen: func(string, string) (net.Listener, error) { return listener, nil }})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	real := manager.forward
	manager.forward = func(ctx context.Context, c net.Conn, d connectorprotocol.IngressDecision, current func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)) error {
		if forward != nil {
			result <- forward(manager, c, d)
			return c.Close()
		}
		// The real path, on an authority that answers what it holds now; ForwardPublicTCP compares it with d.
		err := real(ctx, &forwardedTCPConn{Conn: c, local: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(d.Binding.PublicPort)}}, d, func(ctx context.Context, _ connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
			decisions, _ := authority.Snapshot(ctx)
			if len(decisions) == 0 {
				return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
			}
			return decisions[0], nil
		})
		result <- err
		return err
	}
	if err = manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Shutdown(context.Background()) })
	if err = manager.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	change(authority)
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	listener.conns <- remoteConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 40000}}
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("visitor was not forwarded")
		return nil
	}
}

// A visitor arriving after the listener's copy of the decision expired, and before the next reconcile, is admitted
// on the current one (it was refused: one public TCP connection in a few dozen on a live edge).
func TestPublicTCPVisitorAfterListenerCopyExpiredIsAdmittedOnCurrentAuthority(t *testing.T) {
	held := publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1")
	held.IssuedAt = time.Now().UTC().Add(-9 * time.Second)
	held.ExpiresAt = time.Now().UTC().Add(500 * time.Millisecond)
	err := visitAfterReconcile(t, held, func(a *publicTCPAuthorityFixture) {
		a.set(publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1"))
		time.Sleep(time.Until(held.ExpiresAt) + 10*time.Millisecond)
	}, func(_ *PublicTCPListeners, _ net.Conn, d connectorprotocol.IngressDecision) error {
		return d.Validate(time.Now().UTC())
	})
	if err != nil {
		t.Fatalf("visitor forwarded on a stale decision: %v", err)
	}
}

// A route's generation changes between two reconciles (new connector session, policy, configuration): the visitor is
// admitted on the decision the authority holds now, not refused until the listener reconciles.
func TestPublicTCPVisitorAfterGenerationChangeIsAdmittedOnCurrentDecision(t *testing.T) {
	for name, change := range map[string]func(*connectorprotocol.IngressDecision){
		"connector session": func(d *connectorprotocol.IngressDecision) { d.SessionID = "session_2"; d.ProcessGeneration++ },
		"policy":            func(d *connectorprotocol.IngressDecision) { d.PolicyGeneration++ },
		"configuration": func(d *connectorprotocol.IngressDecision) {
			d.ConfigGeneration++
			d.Binding.RouteGeneration++
		},
		"assignment": func(d *connectorprotocol.IngressDecision) { d.AssignmentGeneration++; d.ConnectorID = "connector_2" },
	} {
		t.Run(name, func(t *testing.T) {
			held := publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1")
			next := held
			change(&next)
			var forwarded connectorprotocol.IngressDecision
			err := visitAfterReconcile(t, held, func(a *publicTCPAuthorityFixture) { a.set(next) }, func(_ *PublicTCPListeners, _ net.Conn, d connectorprotocol.IngressDecision) error {
				forwarded = d
				return nil
			})
			if err != nil || forwarded.Authorize(next, publicTCPOpen(next), next.EdgeNodeID, next.EdgeProcessEpoch, time.Now().UTC()) != nil {
				t.Fatalf("visitor forwarded on %+v, want the current %+v", forwarded, next)
			}
		})
	}
}

func publicTCPOpen(d connectorprotocol.IngressDecision) connectorprotocol.StreamOpen {
	return connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: d.Binding.AccountID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration, RouteID: d.Binding.RouteID, RequestID: "request_test", Kind: "tcp_public"}
}

// Of several current decisions for the listener the newest assignment wins, and between equals the held session.
func TestPublicTCPCurrentDecisionPrefersNewestAssignmentThenHeldSession(t *testing.T) {
	held := publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1")
	replica, newer := held, held
	replica.SessionID, replica.ConnectorID = "session_2", "connector_2"
	newer.SessionID, newer.AssignmentGeneration = "session_3", held.AssignmentGeneration+1
	authority := &publicTCPAuthorityFixture{}
	manager := &PublicTCPListeners{cfg: PublicTCPListenerConfig{Authority: authority}}
	authority.set(replica, held)
	if got := manager.currentDecision(t.Context(), held); got.SessionID != held.SessionID {
		t.Fatalf("session=%s, want the held one", got.SessionID)
	}
	authority.set(held, newer, replica)
	if got := manager.currentDecision(t.Context(), held); got.SessionID != newer.SessionID {
		t.Fatalf("session=%s, want the newest assignment", got.SessionID)
	}
}

// A decision whose carrier is attached on this edge beats one that is not, whatever its assignment or session: the
// newer assignment's carrier may not have arrived yet, and an equal assignment may be a replica held elsewhere.
func TestPublicTCPCurrentDecisionPrefersAttachedCarrier(t *testing.T) {
	held := publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1")
	newer, replica := held, held
	newer.ConnectorID, newer.SessionID, newer.AssignmentGeneration = "connector_3", "session_3", held.AssignmentGeneration+1
	replica.ConnectorID, replica.SessionID = "connector_2", "session_2"
	for name, test := range map[string]struct {
		attached  connectorprotocol.IngressDecision
		decisions []connectorprotocol.IngressDecision
	}{
		"newer assignment not attached": {held, []connectorprotocol.IngressDecision{held, newer}},
		"held session not attached":     {replica, []connectorprotocol.IngressDecision{held, replica}},
		"newer assignment attached":     {newer, []connectorprotocol.IngressDecision{newer, held}},
	} {
		t.Run(name, func(t *testing.T) {
			d := test.attached
			carrier, _ := testEdgeLeaseCarrierPair(t, datacarrier.Identity{AccountID: d.Binding.AccountID, HostID: d.Binding.HostID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: d.ProcessGeneration, Generation: d.ConfigGeneration})
			routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer routes.Close()
			if err := routes.AttachReplica(carrier, "key", "thumb", replicaState(replicaRule(), carrier.Identity().Generation, "assignment_1", "region_01", time.Millisecond, 8)); err != nil {
				t.Fatal(err)
			}
			authority := &publicTCPAuthorityFixture{}
			authority.set(test.decisions...)
			manager := &PublicTCPListeners{cfg: PublicTCPListenerConfig{Authority: authority, Routes: routes}}
			if got := manager.currentDecision(t.Context(), held); got.SessionID != d.SessionID {
				t.Fatalf("session=%s, want the attached %s", got.SessionID, d.SessionID)
			}
		})
	}
}

// The accept-time lookup never widens authority: with the decision revoked, lapsed, or replaced by one of another
// account, tunnel, listener or port, the visitor is refused although the listener's copy has not expired. The
// unchanged case passes authority and stops only at the absent carrier.
func TestPublicTCPVisitorAfterRevokedOrMovedDecisionIsRefused(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*connectorprotocol.IngressDecision) bool
		want   error
	}{
		"unchanged": {func(*connectorprotocol.IngressDecision) bool { return true }, ErrDataCarrierRouteUnavailable},
		"revoked":   {func(*connectorprotocol.IngressDecision) bool { return false }, connectorprotocol.ErrIngressDenied},
		"lapsed": {func(d *connectorprotocol.IngressDecision) bool {
			d.IssuedAt, d.ExpiresAt = d.IssuedAt.Add(-time.Minute), d.IssuedAt.Add(-50*time.Second)
			return true
		}, connectorprotocol.ErrIngressDenied},
		"other account":  {func(d *connectorprotocol.IngressDecision) bool { d.Binding.AccountID = "account_2"; return true }, connectorprotocol.ErrIngressDenied},
		"other tunnel":   {func(d *connectorprotocol.IngressDecision) bool { d.Binding.TunnelID = "tunnel_2"; return true }, connectorprotocol.ErrIngressDenied},
		"other listener": {func(d *connectorprotocol.IngressDecision) bool { d.Binding.ListenerID = "listener_2"; return true }, connectorprotocol.ErrIngressDenied},
		"other port":     {func(d *connectorprotocol.IngressDecision) bool { d.Binding.PublicPort++; return true }, connectorprotocol.ErrIngressDenied},
	} {
		t.Run(name, func(t *testing.T) {
			held := publicTCPListenerDecision(int(edgeports.PublicTCPMin), "listener_1")
			err := visitAfterReconcile(t, held, func(a *publicTCPAuthorityFixture) {
				next := held
				if test.change(&next) {
					a.set(next)
				} else {
					a.set()
				}
			}, nil)
			if !errors.Is(err, test.want) {
				t.Fatalf("err=%v, want %v", err, test.want)
			}
		})
	}
}
