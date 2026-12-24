//go:build linux

package mobile

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

// echoLink is a machine's UDP port that answers every packet with the port and the packet.
type echoLink struct {
	port    int
	handler udpflow.Handler
	done    chan struct{}
	once    sync.Once
}

func (e *echoLink) Send(client netip.AddrPort, payload []byte) {
	go e.handler(client, fmt.Appendf(nil, "%d:%s", e.port, payload)) // a real channel answers later, never inside Send
}
func (e *echoLink) Done() <-chan struct{} { return e.done }
func (e *echoLink) Close() error          { e.once.Do(func() { close(e.done) }); return nil }

type udpTest struct {
	*vpnTest
	opened []*echoLink
	refuse error
}

func newUDPTest(t *testing.T, ports ...int) *udpTest {
	x := &udpTest{vpnTest: newVPNTest(t, nil)}
	x.v.gateway.openPackets = func(_ context.Context, machineID string, port int, handler udpflow.Handler) (udplink.Packets, error) {
		x.mu.Lock()
		defer x.mu.Unlock()
		link := &echoLink{port: port, handler: handler, done: make(chan struct{})}
		x.opened = append(x.opened, link)
		return link, x.refuse
	}
	x.list(ports...)
	return x
}

// list is a fresh listing in which homelab (mch_1) has these UDP ports.
func (x *udpTest) list(ports ...int) {
	services := []api.MachineServicePort{}
	for _, port := range ports {
		services = append(services, api.MachineServicePort{Port: port})
	}
	x.c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}},
		[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "Homelab", UDPServices: services, ExpiresAt: time.Now().Add(time.Hour)}}, "example.test")
}

func (x *udpTest) openedPorts() (ports []int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, link := range x.opened {
		ports = append(ports, link.port)
	}
	return ports
}

func (x *udpTest) dialUDP(port uint16) *gonet.UDPConn {
	x.t.Helper()
	conn, err := gonet.DialUDP(x.app, nil, &tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{100, 127, 1, 7}), Port: port}, ipv4.ProtocolNumber)
	if err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func ask(conn *gonet.UDPConn, text string, wait time.Duration) (string, error) {
	if _, err := conn.Write([]byte(text)); err != nil {
		return "", err
	}
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	buffer := make([]byte, 2048)
	n, err := conn.Read(buffer)
	return string(buffer[:n]), err
}

// The app lists a machine's UDP ports by number, once each, and none of another machine.
func TestInventoryListsUDPPorts(t *testing.T) {
	x := newUDPTest(t, 27015, 53, 27015)
	if got := x.c.inventory.udpPorts("mch_1"); !slices.Equal(got, []int{53, 27015}) {
		t.Fatalf("ports %v", got)
	}
	if got := x.c.inventory.udpPorts("mch_2"); len(got) != 0 {
		t.Fatalf("another machine lists %v", got)
	}
}

// Sockets of an app to one port share one channel, each getting its own answers; another port gets another. The channel
// ends with the last socket.
func TestVPNCarriesUDPToAMachine(t *testing.T) {
	defer func(d time.Duration) { udpClientIdle = d }(udpClientIdle)
	udpClientIdle = time.Second
	x := newUDPTest(t, 19132, 27015)
	a, b, other := x.dialUDP(19132), x.dialUDP(19132), x.dialUDP(27015)
	for i := range 3 {
		for conn, want := range map[*gonet.UDPConn]string{a: "19132:a", b: "19132:b", other: "27015:c"} {
			_, text, _ := strings.Cut(want, ":")
			if got, err := ask(conn, fmt.Sprint(text, i), 5*time.Second); err != nil || got != fmt.Sprint(want, i) {
				t.Fatalf("got %q %v, want %s%d", got, err, want, i)
			}
		}
	}
	ports := x.openedPorts()
	slices.Sort(ports)
	if !slices.Equal(ports, []int{19132, 27015}) {
		t.Fatalf("opened %v, want one channel per port", ports)
	}
	for _, link := range x.opened {
		select {
		case <-link.done:
		case <-time.After(10 * time.Second):
			t.Fatalf("the channel to %d outlived its silent sockets", link.port)
		}
	}
	x.slotsReturned()
}

// A port the machine does not list is refused like any closed port, and works once a new listing has it. A port the
// server refuses is not asked for again with every packet.
func TestVPNRefusesUDP(t *testing.T) {
	x := newUDPTest(t, 19132)
	if got, err := ask(x.dialUDP(53), "q", 3*time.Second); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("an unlisted port answered %q %v, want refused", got, err)
	}
	x.list(19132, 53)
	if got, err := ask(x.dialUDP(53), "q", 5*time.Second); err != nil || got != "53:q" {
		t.Fatalf("a port listed since: %q %v", got, err)
	}
	x.mu.Lock()
	x.refuse = tunnellease.ErrPrivateTCPAccessForbidden
	x.mu.Unlock()
	before := len(x.openedPorts())
	for range 5 {
		if got, err := ask(x.dialUDP(19132), "x", 100*time.Millisecond); err == nil {
			t.Fatalf("a refused port answered %q", got)
		}
	}
	if tries := len(x.openedPorts()) - before; tries != 1 {
		t.Fatalf("a refused port was asked for %d times", tries)
	}
}

// Public UDP leaves the device only through a usable exit node, and never by the device's own network.
func TestVPNPublicUDPNeedsTheExitNode(t *testing.T) {
	x := newUDPTest(t)
	public := netip.MustParseAddr("93.184.216.34")
	set := func(online bool) {
		x.c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", Online: online, AssignedIP: "127.100.1.7"}},
			[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "Homelab", ExpiresAt: time.Now().Add(time.Hour), ExitNode: true}}, "example.test")
	}
	set(true)
	if _, _, _, ok := x.v.openUDPTarget(x.c, public, 443); ok {
		t.Fatal("public UDP was taken without an exit node")
	}
	if err := exitnode.Save(x.c.exitPath(), exitnode.Selection{MachineID: "mch_1", Alias: "Homelab", SelectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	key, owner, _, ok := x.v.openUDPTarget(x.c, public, 443)
	if !ok || owner != "" || key != "exit 93.184.216.34:443" {
		t.Fatalf("through the exit node: %q %q %v", key, owner, ok)
	}
	if _, _, _, ok := x.v.openUDPTarget(x.c, netip.MustParseAddr("192.168.1.10"), 443); ok {
		t.Fatal("an address of this network went to the exit node")
	}
	set(false)
	if _, _, _, ok := x.v.openUDPTarget(x.c, public, 443); ok {
		t.Fatal("an offline exit node took public UDP")
	}
}

// One target keeps a bounded number of app sockets: the longest silent makes room.
func TestUDPLinksAreBounded(t *testing.T) {
	x := newUDPTest(t, 19132)
	first := x.dialUDP(19132)
	if _, err := ask(first, "first", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	for i := range maxUDPLinkClients {
		if got, err := ask(x.dialUDP(19132), "x", 5*time.Second); err != nil {
			t.Fatalf("socket %d: %q %v", i, got, err)
		}
	}
	x.v.udp.mu.Lock()
	defer x.v.udp.mu.Unlock()
	for _, target := range x.v.udp.targets {
		if len(target.clients) != maxUDPLinkClients {
			t.Fatalf("%d sockets kept", len(target.clients))
		}
	}
	if ports := x.openedPorts(); len(ports) != 1 {
		t.Fatalf("%d channels for one port", len(ports))
	}
}
