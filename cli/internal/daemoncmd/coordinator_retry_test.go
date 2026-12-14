package daemoncmd

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
)

// A browser certificate that fails once at start (a second macOS user's daemon on a test Mac timed out issuing it)
// comes back by the coordinator's own retry: no restart and no new topology snapshot.
func TestCoordinatorRetriesTheBrowserGatewayAfterAFailedCertificate(t *testing.T) {
	shorttemp.LocalRoot(t)
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	var issued atomic.Int32
	names := &coordinatorNameClient{}
	c, err := NewCoordinator(CoordinatorConfig{
		RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond,
		NameClient:  names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unexpected dial") },
		IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) {
			if issued.Add(1) == 1 {
				return tls.Certificate{}, errors.New("certificate issuance timed out")
			}
			cert, key, err := ca.IssueCertificate([]string{name})
			if err != nil {
				return tls.Certificate{}, err
			}
			return tls.X509KeyPair(cert, key)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.ctx, c.running = t.Context(), true
	c.mu.Unlock()
	t.Cleanup(c.resetReconcileRetry)
	peer := &daemonrpc.PeerUpdate{PeerId: "machine", Alias: "laptop", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{8080}}
	if err := c.reconcileSnapshot(t.Context(), []*daemonrpc.PeerUpdate{peer}, 1); err != nil {
		t.Fatalf("a browser certificate failure must keep native access: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		pending, web := c.browserPending, len(c.webRoutes)
		c.mu.Unlock()
		if !pending && web == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("browser gateway did not recover by retry: pending=%v webRoutes=%d issued=%d", pending, web, issued.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if issued.Load() < 2 {
		t.Fatalf("certificate issued %d times; want a retry", issued.Load())
	}
}

// A machine name the guard refuses degrades only that item (multi-account hosts): the reconcile succeeds, native
// access stays, doctor's pending step is machine_names, and the retry publishes the names once the guard accepts.
func TestCoordinatorKeepsLocalAccessWhenTheGuardRefusesANameAndRetries(t *testing.T) {
	shorttemp.LocalRoot(t)
	names := &coordinatorNameClient{refuseNames: 1}
	c, err := NewCoordinator(CoordinatorConfig{
		RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond,
		NameClient:  names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unexpected dial") },
		IssueCertificate: func(context.Context, string, string, int) (tls.Certificate, error) {
			return tls.Certificate{}, errors.New("no browser trust in this test")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.ctx, c.running = t.Context(), true
	c.mu.Unlock()
	t.Cleanup(c.resetReconcileRetry)
	peer := &daemonrpc.PeerUpdate{PeerId: "machine", Alias: "laptop", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{8080}}
	if err := c.reconcileSnapshot(t.Context(), []*daemonrpc.PeerUpdate{peer}, 1); err != nil {
		t.Fatalf("a refused name must not fail local access: %v", err)
	}
	c.mu.Lock()
	routes := len(c.routes)
	c.mu.Unlock()
	if routes != 1 {
		t.Fatalf("native access was withdrawn for a refused name: routes=%d", routes)
	}
	if step := c.PendingLocalAccessStep(); step != "machine_names" {
		t.Fatalf("pending step=%q, want machine_names", step)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.PendingLocalAccessStep() == "machine_names" {
		if time.Now().After(deadline) {
			t.Fatal("the refused name was not retried")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A per-port browser listener the guard cannot bind (a port in a Windows excluded range, a refused bind) costs
// only https://<machine>:<port>: native access stays, doctor's pending step is browser_port_listener instead of
// a silent skip, and the retry serves the port once the guard can bind it.
func TestCoordinatorNamesAFailedBrowserPortListenerAndRetries(t *testing.T) {
	shorttemp.LocalRoot(t)
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	names := &coordinatorNameClient{failGatewayPorts: 1}
	c, err := NewCoordinator(CoordinatorConfig{
		RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond,
		NameClient:  names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unexpected dial") },
		IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) {
			cert, key, err := ca.IssueCertificate([]string{name})
			if err != nil {
				return tls.Certificate{}, err
			}
			return tls.X509KeyPair(cert, key)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.ctx, c.running = t.Context(), true
	c.mu.Unlock()
	t.Cleanup(c.resetReconcileRetry)
	peer := &daemonrpc.PeerUpdate{PeerId: "machine", Alias: "laptop", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{8080}}
	if err := c.reconcileSnapshot(t.Context(), []*daemonrpc.PeerUpdate{peer}, 1); err != nil {
		t.Fatalf("a failed browser port listener must not fail local access: %v", err)
	}
	c.mu.Lock()
	routes, web := len(c.routes), len(c.webRoutes)
	c.mu.Unlock()
	if routes != 1 || web != 1 {
		t.Fatalf("routes=%d webRoutes=%d: want native access and the browser gateway kept", routes, web)
	}
	if step := c.PendingLocalAccessStep(); step != "browser_port_listener" {
		t.Fatalf("pending step=%q, want browser_port_listener", step)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.PendingLocalAccessStep() != "" {
		if time.Now().After(deadline) {
			t.Fatal("the failed browser port listener was not retried")
		}
		time.Sleep(5 * time.Millisecond)
	}
	names.mu.Lock()
	served := names.gateway[8080]
	names.mu.Unlock()
	if served == "" {
		t.Fatal("the retry did not acquire the port listener")
	}
}

// A port another program or the OS owns (sshd on 22, a Windows excluded port range) cannot be served by any retry:
// like a native port conflict it is not a pending step, so pb doctor stays healthy on a Windows PC whose
// peers export port 22, and the ports that can be bound are still served (Windows test machine, 2026-11-14).
func TestCoordinatorDoesNotNagAboutABrowserPortAnotherProgramOwns(t *testing.T) {
	shorttemp.LocalRoot(t)
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	names := &coordinatorNameClient{conflictPorts: map[int]bool{22: true}}
	c, err := NewCoordinator(CoordinatorConfig{
		NameClient:  names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unexpected dial") },
		IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) {
			cert, key, err := ca.IssueCertificate([]string{name})
			if err != nil {
				return tls.Certificate{}, err
			}
			return tls.X509KeyPair(cert, key)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.ctx, c.running = t.Context(), true
	c.mu.Unlock()
	t.Cleanup(c.resetReconcileRetry)
	peer := &daemonrpc.PeerUpdate{PeerId: "machine", Alias: "laptop", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{22, 8080}}
	if err := c.reconcileSnapshot(t.Context(), []*daemonrpc.PeerUpdate{peer}, 1); err != nil {
		t.Fatal(err)
	}
	if step := c.PendingLocalAccessStep(); step != "" {
		t.Fatalf("pending step=%q: a port another program owns must not make pb doctor warn", step)
	}
	names.mu.Lock()
	served22, served8080 := names.gateway[22], names.gateway[8080]
	names.mu.Unlock()
	if served22 != "" || served8080 == "" {
		t.Fatalf("gateway listeners 22=%q 8080=%q: want only 8080 served", served22, served8080)
	}
}

// Another program on :443 turns the browser gateway off; on :80 alone only the http:// links go. Native access
// stays, doctor's pending step names the port with the owner the OS named, and the retry brings everything back
// once the port is free.
func TestCoordinatorNamesABusyGatewayPortAndRestoresBrowserURLsWhenItIsFree(t *testing.T) {
	for _, c := range []struct {
		port     int
		step     string
		webWhile int
	}{{443, "browser_gateway_port", 0}, {80, "browser_http_port", 1}} {
		t.Run(strconv.Itoa(c.port), func(t *testing.T) { testBusyGatewayPortRestored(t, c.port, c.step, c.webWhile) })
	}
}

func testBusyGatewayPortRestored(t *testing.T, port int, wantStep string, webWhile int) {
	shorttemp.LocalRoot(t)
	restoreOwner := browserGatewayPortOwner
	browserGatewayPortOwner = func() string { return "nginx, PID 4242" }
	t.Cleanup(func() { browserGatewayPortOwner = restoreOwner })
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	names := &coordinatorNameClient{conflictPorts: map[int]bool{port: true}}
	c, err := NewCoordinator(CoordinatorConfig{
		RetryBase: 10 * time.Millisecond, RetryMax: 50 * time.Millisecond,
		NameClient:  names,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unexpected dial") },
		IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) {
			cert, key, err := ca.IssueCertificate([]string{name})
			if err != nil {
				return tls.Certificate{}, err
			}
			return tls.X509KeyPair(cert, key)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.ctx, c.running = t.Context(), true
	c.mu.Unlock()
	t.Cleanup(c.resetReconcileRetry)
	peer := &daemonrpc.PeerUpdate{PeerId: "machine", Alias: "laptop", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{8080}}
	if err := c.reconcileSnapshot(t.Context(), []*daemonrpc.PeerUpdate{peer}, 1); err != nil {
		t.Fatalf("a busy gateway port must not fail local access: %v", err)
	}
	c.mu.Lock()
	routes, web := len(c.routes), len(c.webRoutes)
	c.mu.Unlock()
	if routes != 1 || web != webWhile {
		t.Fatalf("routes=%d webRoutes=%d: want native access kept and %d browser gateways", routes, web, webWhile)
	}
	if step, detail := c.PendingLocalAccessStep(), c.PendingLocalAccessDetail(); step != wantStep || detail != "nginx, PID 4242" {
		t.Fatalf("pending step=%q detail=%q", step, detail)
	}
	select {
	case <-c.LocalAccessChanged(): // the busy port woke the inventory once; pb doctor now shows it
	default:
		t.Fatal("setting the busy gateway port did not wake the inventory")
	}
	names.mu.Lock()
	delete(names.conflictPorts, port) // the other program stopped
	names.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for c.PendingLocalAccessStep() != "" {
		if time.Now().After(deadline) {
			t.Fatal("browser URLs did not come back after the port was freed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-c.LocalAccessChanged(): // clearing the step wakes the inventory so pb doctor stops naming it
	case <-time.After(5 * time.Second):
		t.Fatal("clearing the busy gateway port did not wake the inventory")
	}
	c.mu.Lock()
	web = len(c.webRoutes)
	gateway, up := c.webRoutes[splitdns.BrowserGatewayHostname]
	c.mu.Unlock()
	if web != 1 || !up || !gateway.proxy.ServesHTTP() {
		t.Fatalf("webRoutes=%d after the retry, want the browser gateway back with :80", web)
	}
}
