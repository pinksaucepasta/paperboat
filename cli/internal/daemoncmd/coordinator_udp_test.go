package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/udpflow"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
)

// memoryPackets is a protected UDP address whose local clients are a test.
type memoryPackets struct {
	in     chan string
	out    chan string
	closed chan struct{}
	once   sync.Once
}

func (m *memoryPackets) Serve(handler func(netip.AddrPort, []byte)) error {
	for {
		select {
		case text := <-m.in:
			handler(testUDPClient, []byte(text))
		case <-m.closed:
			return net.ErrClosed
		}
	}
}
func (m *memoryPackets) Send(client netip.AddrPort, payload []byte) {
	m.out <- client.String() + " " + string(payload)
}
func (m *memoryPackets) Close() error { m.once.Do(func() { close(m.closed) }); return nil }

var testUDPClient = netip.MustParseAddrPort("127.0.0.1:5000")

func (c *coordinatorNameClient) AcquireMachineUDP(_ context.Context, _, _, _ string, ip netip.Addr, port int) (machineguard.PacketListener, netip.Addr, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failAcquire != nil {
		return nil, netip.Addr{}, c.failAcquire
	}
	packets := &memoryPackets{in: make(chan string, 8), out: make(chan string, 8), closed: make(chan struct{})}
	if c.packets == nil {
		c.packets = map[string]*memoryPackets{}
	}
	c.packets[fmt.Sprint(ip, ":", port)] = packets
	return packets, ip, nil
}

func (c *coordinatorNameClient) packetsAt(address string) *memoryPackets {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.packets[address]
}

// echoPackets answers every packet with its target's name.
type echoPackets struct {
	target  string
	handler udpflow.Handler
	done    chan struct{}
	once    sync.Once
}

func (e *echoPackets) Send(client netip.AddrPort, payload []byte) {
	go e.handler(client, append([]byte(e.target+" "), payload...)) // a real channel answers later, never inside Send
}
func (e *echoPackets) Done() <-chan struct{} { return e.done }
func (e *echoPackets) Close() error          { e.once.Do(func() { close(e.done) }); return nil }

func startUDPCoordinator(t *testing.T, names *coordinatorNameClient) (*Coordinator, func() []*echoPackets) {
	t.Helper()
	var mu sync.Mutex
	var opened []*echoPackets
	open := func(target string, handler udpflow.Handler) (udplink.Packets, error) {
		mu.Lock()
		defer mu.Unlock()
		e := &echoPackets{target: target, handler: handler, done: make(chan struct{})}
		opened = append(opened, e)
		return e, nil
	}
	refuse := errors.New("no TCP here")
	c, err := NewCoordinator(CoordinatorConfig{
		AccountID: "acct", NameClient: names, ReconcileTimeout: 5 * time.Second,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, refuse },
		DialService: func(context.Context, string, uint16) (net.Conn, error) { return nil, refuse },
		OpenMachinePackets: func(_ context.Context, machine string, port int, handler udpflow.Handler) (udplink.Packets, error) {
			return open(fmt.Sprint(machine, ":", port), handler)
		},
		OpenServicePackets: func(_ context.Context, service string, port uint16, handler udpflow.Handler) (udplink.Packets, error) {
			return open(fmt.Sprint(service, ":", port), handler)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx = t.Context()
	return c, func() []*echoPackets { mu.Lock(); defer mu.Unlock(); return slices.Clone(opened) }
}

func expectPacket(t *testing.T, from *memoryPackets, want string) {
	t.Helper()
	select {
	case got := <-from.out:
		if got != testUDPClient.String()+" "+want {
			t.Fatalf("answer %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no answer %q", want)
	}
}

// A machine's UDP ports and a published host's are served at the same address and name as their TCP ports, each packet
// reaches its own target and the answer its client; a snapshot that no longer lists a port closes it and its channel.
func TestCoordinatorServesUDPPorts(t *testing.T) {
	names := &coordinatorNameClient{}
	c, opened := startUDPCoordinator(t, names)
	peers := func(udp []int32, ports string) []*daemonrpc.PeerUpdate {
		return []*daemonrpc.PeerUpdate{{PeerId: "m_home", Alias: "Home", AssignedIp: "127.100.1.22", Approved: true, Online: true, UDPPorts: udp,
			Services: []daemonrpc.ServiceUpdate{{ID: "svc_nas", Name: "nas", Names: []string{"nas.home"}, Address: "127.100.130.7", Ports: ports}}}}
	}
	if err := c.replaceGuardedRoutes(t.Context(), peers([]int32{51821, 27015}, "53/udp")); err != nil {
		t.Fatal(err)
	}
	names.mu.Lock()
	machine, nas := names.names["home."+testBrowserDomain], names.names["nas.home."+testBrowserDomain]
	names.mu.Unlock()
	if machine.String() != "127.100.1.22" || nas.String() != "127.100.130.7" {
		t.Fatalf("a machine and a host with UDP ports only have names %v and %v", machine, nas)
	}
	game, dns := names.packetsAt("127.100.1.22:27015"), names.packetsAt("127.100.130.7:53")
	if game == nil || dns == nil {
		t.Fatal("a UDP port has no listener")
	}
	game.in <- "join"
	expectPacket(t, game, "m_home:27015 join")
	dns.in <- "question"
	expectPacket(t, dns, "svc_nas:53 question")
	game.in <- "again"
	expectPacket(t, game, "m_home:27015 again")
	if n := len(opened()); n != 2 {
		t.Fatalf("%d channels for two targets", n)
	}
	// Unpublished: the port and its channel end; the other stays.
	if err := c.replaceGuardedRoutes(t.Context(), peers([]int32{51821}, "53/udp")); err != nil {
		t.Fatal(err)
	}
	for _, e := range opened() {
		if e.target == "m_home:27015" {
			select {
			case <-e.done:
			case <-time.After(5 * time.Second):
				t.Fatal("the channel of a withdrawn port stayed open")
			}
		}
	}
	select {
	case <-game.closed:
	default:
		t.Fatal("a withdrawn UDP port still listens")
	}
	dns.in <- "still"
	expectPacket(t, dns, "svc_nas:53 still")
}

// TCP and UDP of one number are two ports: withdrawing one leaves the other.
func TestCoordinatorKeepsTCPAndUDPOfOneNumberApart(t *testing.T) {
	names := &coordinatorNameClient{}
	c, _ := startUDPCoordinator(t, names)
	peer := &daemonrpc.PeerUpdate{PeerId: "m", Alias: "home", AssignedIp: "127.100.1.22", Approved: true, Online: true, ExportedPorts: []int32{8443}, UDPPorts: []int32{8443}}
	routes := func() (keys []string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, route := range c.routes {
			keys = append(keys, route.authorization())
		}
		slices.Sort(keys)
		return keys
	}
	if err := c.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(routes(), " "); got != "m:8443 m:8443/udp" {
		t.Fatalf("routes %q", got)
	}
	peer.ExportedPorts = nil
	if err := c.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(routes(), " "); got != "m:8443/udp" {
		t.Fatalf("routes after TCP was withdrawn: %q", got)
	}
}

// TCP ports are served first; UDP ports share what is left, and the rest is counted as left out.
func TestLimitsGiveUDPPortsWhatTCPLeaves(t *testing.T) {
	ports := func(n int) (out []int32) {
		for i := range n {
			out = append(out, int32(20000+i))
		}
		return out
	}
	peers := []*daemonrpc.PeerUpdate{
		{PeerId: "a", Alias: "a", Approved: true, Online: true, ExportedPorts: ports(machineguard.MaxMachineListeners - 10), UDPPorts: ports(30)},
		{PeerId: "b", Alias: "b", Approved: true, Online: true, UDPPorts: ports(3)},
	}
	kept, _, left := routableWithinLimits(peers)
	if len(kept) != 2 || len(kept[0].ExportedPorts) != machineguard.MaxMachineListeners-10 || len(kept[0].UDPPorts) != 7 || len(kept[1].UDPPorts) != 3 || left != 23 {
		t.Fatalf("kept %d machines, tcp %d, udp %d and %d, left out %d", len(kept), len(kept[0].ExportedPorts), len(kept[0].UDPPorts), len(kept[1].UDPPorts), left)
	}
}
