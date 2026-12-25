package edgehttp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// udpUsage is a meter that can be made to fail.
type udpUsage struct {
	in, out atomic.Uint64
	fail    atomic.Bool
}

func (u *udpUsage) Record(_, _ string, _ uint64, in, out uint64, _ string) error {
	if u.fail.Load() {
		return errors.New("usage store is full")
	}
	u.in.Add(in)
	u.out.Add(out)
	return nil
}

func udpDecision(port uint16) connectorprotocol.IngressDecision {
	d := publicTCPDecision(time.Now().UTC(), port)
	d.Binding.Protocol, d.Binding.OriginScheme, d.Binding.IdleTimeoutMS = "udp", "udp", 60_000
	d.Binding.ListenerID = "listener_udp"
	return d
}

// udpHolder attaches a machine whose service answers each packet with answer(packet).
func udpHolder(t *testing.T, n *tcpNode, port uint16, answer func([]byte) [][]byte) *testCarrierClient {
	t.Helper()
	carrier, machine := testEdgeLeaseCarrierPair(t, replicaIdentity("host_pinned", "connector_pinned", "session_pinned", 3))
	if err := n.routes.AttachReplica(carrier, "key", "thumb", replicaState(replicaRule(), carrier.Identity().Generation, "assignment_1", "region_01", time.Millisecond, 8)); err != nil {
		t.Fatal(err)
	}
	n.authority.set(udpDecision(port))
	go func() {
		for {
			stream, open, err := machine.AcceptStream(context.Background())
			if err != nil {
				return
			}
			if open.Kind != connectorprotocol.UDPPublic {
				_ = stream.Close()
				continue
			}
			var mu sync.Mutex
			var channel *udpflow.Channel
			mu.Lock()
			channel, err = udpflow.Accept(stream, nil, udpflow.IDOf(open.RequestID), func(client netip.AddrPort, payload []byte) {
				mu.Lock()
				defer mu.Unlock()
				for _, reply := range answer(payload) {
					channel.Send(client, reply)
				}
			}, nil)
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return machine
}

func echoAnswer(p []byte) [][]byte { return [][]byte{append([]byte("re:"), p...)} }

func udpClient(t *testing.T, port uint16) *net.UDPConn {
	t.Helper()
	c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.UDPConn)
}

// ask sends one packet and returns the answer, nil when none came in time.
func ask(t *testing.T, c *net.UDPConn, payload []byte, wait time.Duration) []byte {
	t.Helper()
	if _, err := c.Write(payload); err != nil {
		return nil
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	b := make([]byte, 65536)
	n, err := c.Read(b)
	if err != nil {
		return nil
	}
	return b[:n]
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// startUDP runs an edge that holds the tunnel of a free port, and reconciles it.
func startUDP(t *testing.T, cfg DataCarrierRouteRegistryConfig, answer func([]byte) [][]byte) (*tcpNode, uint16, *testCarrierClient) {
	t.Helper()
	n := newTCPNode(t, true, cfg.AddressAllowed)
	n.routes.usage = cfg.Usage
	port := freePublicPort(t)
	machine := udpHolder(t, n, port, answer)
	if err := n.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	return n, port, machine
}

// The test node's reconcile interval is an hour: only the wake of the route's activation can serve the first packet.
func TestPublicUDPServesARouteAsSoonAsItIsActivated(t *testing.T) {
	n, port := newTCPNode(t, true, nil), freePublicPort(t)
	udpHolder(t, n, port, echoAnswer)
	n.p.Wake()
	c := udpClient(t, port)
	waitFor(t, "the first answer", func() bool { return ask(t, c, []byte("hello"), 100*time.Millisecond) != nil })
}

func TestPublicUDPServesClientsAndCountsTheirBytes(t *testing.T) {
	usage := &udpUsage{}
	_, port, _ := startUDP(t, DataCarrierRouteRegistryConfig{Usage: usage}, echoAnswer)
	var clients sync.WaitGroup
	for i := range 20 {
		c := udpClient(t, port)
		clients.Go(func() {
			payload := bytes.Repeat([]byte{byte(i)}, 1400) // each client gets its own answers
			if got := ask(t, c, payload, 5*time.Second); !bytes.Equal(got, append([]byte("re:"), payload...)) {
				t.Errorf("client %d got %d bytes", i, len(got))
			}
		})
	}
	clients.Wait()
	waitFor(t, "the exact byte counts", func() bool { return usage.in.Load() == 20*1400 && usage.out.Load() == 20*1403 })
}

func TestPublicUDPStopsWhenTheTunnelIsRevoked(t *testing.T) {
	n, port, _ := startUDP(t, DataCarrierRouteRegistryConfig{}, echoAnswer)
	c := udpClient(t, port)
	if ask(t, c, []byte("hello"), 5*time.Second) == nil {
		t.Fatal("no answer before the revoke")
	}
	n.authority.set()
	if err := n.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, c, []byte("hello"), 300*time.Millisecond); got != nil {
		t.Fatalf("a revoked tunnel answered %q", got)
	}
	// The port is free again: the socket and its flows are gone.
	conn, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatalf("the port is still bound: %v", err)
	}
	_ = conn.Close()
}

func TestPublicUDPAppliesTheOwnersIPRules(t *testing.T) {
	var allowed atomic.Bool
	_, port, _ := startUDP(t, DataCarrierRouteRegistryConfig{AddressAllowed: func(host, address string) bool {
		return host == "tcp.customer.test" && address == "127.0.0.1" && allowed.Load()
	}}, echoAnswer)
	c := udpClient(t, port)
	if got := ask(t, c, []byte("hello"), 500*time.Millisecond); got != nil {
		t.Fatalf("a refused address got %q", got)
	}
	allowed.Store(true)
	waitFor(t, "an allowed address to be served", func() bool { return ask(t, c, []byte("hello"), 200*time.Millisecond) != nil })
}

func TestPublicUDPPassesNothingItCannotCount(t *testing.T) {
	usage := &udpUsage{}
	usage.fail.Store(true)
	_, port, _ := startUDP(t, DataCarrierRouteRegistryConfig{Usage: usage}, echoAnswer)
	c := udpClient(t, port)
	_ = ask(t, c, []byte("first"), 2*time.Second)
	waitFor(t, "traffic to stop", func() bool { return ask(t, c, []byte("x"), 200*time.Millisecond) == nil })
	usage.fail.Store(false)
	waitFor(t, "traffic to return", func() bool { return ask(t, c, []byte("x"), 200*time.Millisecond) != nil })
	if usage.in.Load() < uint64(len("first")) {
		t.Fatal("bytes sent while the meter failed were forgotten")
	}
}

func TestPublicUDPContinuesOverTheMachinesNextCarrier(t *testing.T) {
	n, port, machine := startUDP(t, DataCarrierRouteRegistryConfig{}, echoAnswer)
	c := udpClient(t, port)
	if ask(t, c, []byte("hello"), 5*time.Second) == nil {
		t.Fatal("no answer over the first carrier")
	}
	_ = machine.Close()
	udpHolder(t, n, port, echoAnswer)
	waitFor(t, "an answer over the next carrier", func() bool { return ask(t, c, []byte("hello"), 200*time.Millisecond) != nil })
}

// A forged address must not be flooded through any path: here a service with a huge answer behind a second edge.
func TestPublicUDPBoundsRepliesToAnAddressThatNeverAnswers(t *testing.T) {
	big := make([][]byte, 700)
	for i := range big {
		big[i] = bytes.Repeat([]byte{byte(i)}, 1400)
	}
	port := freePublicPort(t)
	holder := newTCPNode(t, false, nil)
	udpHolder(t, holder, port, func([]byte) [][]byte { return big })
	entry := newTCPNode(t, true, nil)
	entry.p.SetForwarding(ForwardHooks{Forwarder: &udpDirectory{holder: holder, port: port}})
	if err := entry.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	victim := udpClient(t, port)
	total := 0
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		total += len(ask(t, victim, []byte("gets"), 50*time.Millisecond))
	}
	if total == 0 {
		t.Fatal("the first answer did not come through")
	}
	if total > 64<<10+256<<10+3*256<<10 {
		t.Fatalf("%d bytes went to an address that never answered", total)
	}
}

// udpDirectory is a forwarder over one in-process holder.
type udpDirectory struct {
	directory
	holder *tcpNode
	port   uint16
}

func (d *udpDirectory) UDPPorts() []nodemesh.EntryPort {
	return []nodemesh.EntryPort{testPort(d.port)}
}

func (d *udpDirectory) ForwardUDP(_ context.Context, port nodemesh.EntryPort, trusted []netip.AddrPort, handler udpflow.Handler) (*udpflow.Channel, error) {
	near, far := net.Pipe()
	id := udpflow.IDOf("request_forwarded")
	failed := make(chan error, 1)
	go func() {
		failed <- d.holder.p.InjectUDP(far, nil, id, port, trusted, func() error { _, err := far.Write([]byte{'k'}); return err })
	}()
	acked := make(chan error, 1)
	go func() { _, err := io.ReadFull(near, make([]byte, 1)); acked <- err }()
	select {
	case err := <-failed:
		if err != nil {
			return nil, err
		}
	case err := <-acked:
		if err != nil {
			return nil, err
		}
	}
	return udpflow.Open(near, nil, id, handler, nil)
}

func TestPublicUDPForwardedFromAnotherEdge(t *testing.T) {
	usage := &udpUsage{}
	port := freePublicPort(t)
	var seen atomic.Value
	holder := newTCPNode(t, false, func(_, address string) bool { seen.Store(address); return true })
	holder.routes.usage = usage
	udpHolder(t, holder, port, echoAnswer)
	entry := newTCPNode(t, true, nil)
	entry.p.SetForwarding(ForwardHooks{Forwarder: &udpDirectory{holder: holder, port: port}})
	if err := entry.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, udpClient(t, port), []byte("hello"), 5*time.Second); string(got) != "re:hello" {
		t.Fatalf("answer through the second edge = %q", got)
	}
	if seen.Load() != "127.0.0.1" {
		t.Fatalf("the holder's IP rules saw %v", seen.Load())
	}
	waitFor(t, "the holder to count the bytes once", func() bool { return usage.in.Load() == 5 && usage.out.Load() == 8 })
	// Without a tunnel the holder refuses before the other edge is told it may send.
	holder.authority.set()
	if err := holder.p.InjectUDP(nil, nil, udpflow.ID{}, testPort(port), nil, func() error { t.Error("accepted"); return nil }); !errors.Is(err, errNoPublicUDPTunnel) {
		t.Fatalf("inject without a tunnel = %v", err)
	}
}

// Proven clients keep their full rate across an edge restart: the next process reads what this one saved.
func TestPublicUDPKeepsProvenClientsAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	client := netip.MustParseAddrPort("192.0.2.7:4000")
	port := freePublicPort(t)
	first := newTCPNode(t, true, nil)
	first.p.cfg.StateDir = dir
	udpHolder(t, first, port, echoAnswer)
	if err := first.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	table := func(n *tcpNode) *udpflow.Table {
		n.p.udp.mu.Lock()
		defer n.p.udp.mu.Unlock()
		return (*n.p.udp.ports[port].back.Load()).table()
	}
	table(first).Trust([]netip.AddrPort{client}, time.Now())
	table(first).Inbound(client, []byte("x"), time.Now())
	if err := first.p.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := newTCPNode(t, true, nil)
	second.p.cfg.StateDir = dir
	udpHolder(t, second, port, echoAnswer)
	if err := second.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	table(second).Inbound(client, []byte("x"), time.Now())
	if proven := table(second).Proven(); len(proven) != 1 || proven[0] != client {
		t.Fatalf("proven after the restart = %v", proven)
	}
}

func TestValidUDPClient(t *testing.T) {
	for address, want := range map[string]bool{"192.0.2.1:53": true, "[2001:db8::1]:9": true, "192.0.2.1:0": false, "0.0.0.0:9": false, "224.0.0.1:9": false, "255.255.255.255:9": false, "169.254.1.1:9": false, "[fe80::1]:9": false} {
		if got := validUDPClient(netip.MustParseAddrPort(address)); got != want {
			t.Errorf("%s = %t", address, got)
		}
	}
}

var _ udpForwarder = (*forward.Mesh)(nil)
