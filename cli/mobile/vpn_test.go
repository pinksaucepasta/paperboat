//go:build linux

package mobile

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/pipe"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// A machine port is dialed before the app's TCP handshake completes, as tailscale's forwardTCP
// (wgengine/netstack/netstack.go:1816-1853): a port the machine does not serve is refused at once with a RST, never
// accepted and then closed with no bytes. Phone test 2026-12-15: a typed bare 100.127.x.y showed
// ERR_SSL_PROTOCOL_ERROR after a long wait instead of falling back to http, as it does over Tailscale.
func TestVPNRefusesUnservedMachinePortsBeforeTheHandshake(t *testing.T) {
	x := newVPNTest(t, map[int]func() (net.Conn, error){8000: answering("served")}) // homelab lists 8000 and 9000
	// A listed port that answers carries the machine's bytes.
	if got := x.read(8000); got != "served" || !slices.Equal(x.dials(), []int{8000}) {
		t.Fatalf("listed port 8000 read %q; want the machine's bytes", got)
	}
	// A listed port the machine cannot be reached on, and a port it does not list (refused after one fresh read of the
	// listing, without asking the server), are refused before the handshake completes.
	for _, port := range []uint16{9000, 4444} {
		x.refusedPromptly(port)
	}
	if d := x.dials(); !slices.Equal(d, []int{9000}) || x.refreshCount() != 1 {
		t.Fatalf("dialed %v, refreshed the listing %d times; want only 9000 dialed and one refresh", d, x.refreshCount())
	}
	// 443 waits for the hello (a hello naming the machine is the front desk); one naming nothing, as a browser's for a
	// bare address, is reset at once when the machine serves no 443, without asking the server.
	conn := x.connect(443)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	err := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).Handshake() //nolint:gosec // only the hello matters
	if err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("443 hello without a name: %v; want the connection reset", err)
	}
	if d := x.dials(); len(d) != 0 {
		t.Fatalf("dialed %v for a 443 the machine does not serve", d)
	}
	x.slotsReturned()
}

// On a machine's 443 the hello decides: a hello naming the machine is the front desk, answered here even while the
// machine's own 443 is remembered as refused, and without reading the listing; any other hello is carried to the
// machine's own TLS. A port missing from the listing reads it once more, so a service started since connects.
func TestVPNMachine443FrontDeskPassThroughAndFreshListing(t *testing.T) {
	machineTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "machine-tls") }))
	defer machineTLS.Close()
	x := newVPNTest(t, map[int]func() (net.Conn, error){
		443:  func() (net.Conn, error) { return net.Dial("tcp", machineTLS.Listener.Addr().String()) },
		7000: answering("seven"),
	})
	x.v.listing.refresh = func(context.Context) error { // the machine has started 443 and 7000 since the last listing
		x.count()
		listMachinePorts(x.c, 8000, 9000, 443, 7000)
		return nil
	}
	x.v.guard.refuse("mch_1", 443)
	// The page's own reachability check is the one dial (its first listed port); the 443 itself is not dialed.
	if status, _ := x.get("homelab.example.test"); status != http.StatusOK || !slices.Equal(x.dials(), []int{8000}) || x.refreshCount() != 0 {
		t.Fatalf("front desk: status %d; want the machine's page with only its reachability dial and no listing read", status)
	}
	x.v.guard.mu.Lock()
	delete(x.v.guard.refusals, refusalKey("mch_1", 443))
	x.v.guard.mu.Unlock()
	if status, body := x.get(""); status != http.StatusOK || body != "machine-tls" || !slices.Equal(x.dials(), []int{443}) || x.refreshCount() != 1 {
		t.Fatalf("hello naming nothing: status %d body %q; want the machine's own 443 after one listing read", status, body)
	}
	if got := x.read(7000); got != "seven" || x.refreshCount() != 1 {
		t.Fatalf("port 7000 read %q after %d listing reads; want the machine's bytes from the same read", got, x.refreshCount())
	}
	x.slotsReturned()
}

// A typed bare machine address opens the machine as its name does. Phone test 2026-12-16: a machine serving only
// 8765 opened nothing at 100.127.x.y (Chrome's no-SNI https attempt is reset with no 443, and its http fallback was
// refused).
// http to a machine with nothing on 80 now gets the machine's page, the page https://<name> shows; a machine that
// serves 80 still gets its own.
func TestVPNBareAddressOpensTheMachineAsItsNameDoes(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "machine-80") }))
	defer site.Close()
	toSite := func() (net.Conn, error) { return net.Dial("tcp", site.Listener.Addr().String()) }
	x := newVPNTest(t, map[int]func() (net.Conn, error){80: toSite, 8765: toSite})
	listMachinePorts(x.c, 8765)
	// What Chrome does for a typed address: https first (a hello with no SNI on 443), then http once that fails.
	conn := x.connect(443)
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	err := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).Handshake() //nolint:gosec // only the hello matters
	_ = conn.Close()
	if err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("443 hello without a name: %v; want the connection reset so Chrome falls back to http", err)
	}
	for _, host := range []string{"100.127.1.7", "homelab.example.test"} {
		if status, body := x.getHTTP(host); status != http.StatusOK || !strings.Contains(body, "8765") {
			t.Fatalf("http://%s/ with nothing on 80: status %d, body %.200q; want the machine's page listing 8765", host, status, body)
		}
	}
	// Nothing was forwarded: the two page loads made the one shared reachability dial, of the machine's first port.
	if d := x.dials(); !slices.Equal(d, []int{8765}) {
		t.Fatalf("the machine's page dialed %v; want its one shared reachability check of 8765", d)
	}
	x.refusedPromptly(81) // any other port the machine does not serve is still refused
	// A Host naming another route gets no more than the gateway at 100.127.0.1 gives any app: that route.
	if status, body := x.getHTTP("8765.homelab.example.test"); status != http.StatusOK || body != "machine-80" || !slices.Equal(x.dials(), []int{8765}) {
		t.Fatalf("Host 8765.homelab on the machine address: status %d, body %q; want the 8765 route, as at the gateway", status, body)
	}
	listMachinePorts(x.c, 80, 8765)
	if status, body := x.getHTTP("100.127.1.7"); status != http.StatusOK || body != "machine-80" || !slices.Equal(x.dials(), []int{80}) {
		t.Fatalf("http to a machine serving 80: status %d, body %q; want the machine's own", status, body)
	}
	x.slotsReturned()
}

// A connection handed to the gateway's http server (a machine's page, the front desk, 100.127.0.1) keeps its flow and
// machine slots until it closes, so idle ones cannot pile up past the caps; an offline machine's page is refused.
func TestVPNPageConnectionsHoldTheirSlots(t *testing.T) {
	x := newVPNTest(t, nil)
	listMachinePorts(x.c, 8765)
	var idle []*gonet.TCPConn
	for range maxMachineFlows {
		idle = append(idle, x.connect(80))
	}
	x.refusedPromptly(80)
	for _, conn := range idle {
		_ = conn.Close()
	}
	x.slotsReturned()
	if status, _ := x.getHTTP("100.127.1.7"); status != http.StatusOK {
		t.Fatalf("page after the idle connections closed: status %d", status)
	}
	x.c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", AssignedIP: "127.100.1.7"}}, nil, "example.test")
	x.refusedPromptly(80)
	x.slotsReturned()
}

// Only the server's refusals are remembered: a grant refused or a port not announced, never a path that failed.
func TestFlowGuardDialRemembersOnlyServerRefusals(t *testing.T) {
	g := newFlowGuard()
	for port, c := range map[int]struct {
		err        error
		remembered bool
	}{
		1: {fmt.Errorf("grant_issue: %w", &api.APIError{Code: "service_not_announced"}), true},
		2: {fmt.Errorf("grant_issue: %w", tunnellease.ErrPrivateTCPAccessForbidden), true},
		3: {errors.New("peer connect: no path"), false},
		4: {&api.APIError{Code: "server_busy"}, false},
	} {
		_, err := g.dial(t.Context(), func(context.Context, string, int) (net.Conn, error) { return nil, c.err }, "mch_1", port)
		if !errors.Is(err, c.err) || g.refused("mch_1", port) != c.remembered {
			t.Errorf("%v: err %v, remembered %v; want %v", c.err, err, g.refused("mch_1", port), c.remembered)
		}
	}
}

// A port missing from the listing reads it again: misses share the refresh in flight, refreshes start at most every
// listingRefresh, while the last one failed the server decides, and a failure streak is reported once (never when the
// VPN stops).
func TestPortListingSharesBoundsAndReportsRefreshes(t *testing.T) {
	c := testCore(t) // homelab (mch_1) lists 8000 and 9000
	allowReports(t)
	var calls atomic.Int32
	release := make(chan error)
	l := &portListing{core: c, refresh: func(context.Context) error {
		calls.Add(1)
		err := <-release
		if err == nil {
			listMachinePorts(c, 8000, 9000, 7000)
		}
		return err
	}}
	ctx := t.Context()
	served := make(chan bool, 2)
	go func() { served <- l.serves(ctx, "mch_1", 7000) }()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	go func() { served <- l.serves(ctx, "mch_1", 7000) }() // misses while the first refresh runs
	time.Sleep(20 * time.Millisecond)
	release <- nil
	servedByMiss1, servedByMiss2 := <-served, <-served // two receives: one per miss
	if !servedByMiss1 || !servedByMiss2 || calls.Load() != 1 {
		t.Fatalf("two misses during one refresh made %d refreshes; want both served by one", calls.Load())
	}
	if l.serves(ctx, "mch_1", 7001) || calls.Load() != 1 {
		t.Fatalf("a miss within listingRefresh refreshed again (%d) or was served", calls.Load())
	}
	streak := func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.failing["vpn_listing"].reference }
	fail := func(ctx context.Context, err error) bool {
		l.at = time.Now().Add(-listingRefresh)
		go func() { release <- err }()
		return l.serves(ctx, "mch_1", 7001)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if !fail(stopped, context.Canceled) || streak() != "" {
		t.Fatalf("a refresh ended by the VPN stopping was reported (%q) or refused the port", streak())
	}
	if !fail(ctx, errors.New("services read failed")) || streak() == "" {
		t.Fatal("a failed refresh did not leave the port to the server or was not reported")
	}
	first := streak()
	if !fail(ctx, errors.New("services read failed")) || streak() != first {
		t.Fatalf("the same failure was reported again in its streak: %q then %q", first, streak())
	}
	if !l.serves(ctx, "mch_1", 7002) || calls.Load() != 4 {
		t.Fatalf("within listingRefresh of a failed refresh the port was refused, or refreshed again (%d)", calls.Load())
	}
}

type vpnTest struct {
	t         *testing.T
	c         *Core
	v         *vpnStack
	app       *stack.Stack
	mu        sync.Mutex
	dialed    []int
	refreshes int
}

// newVPNTest is the VPN stack with another app on the device in front of it; homelab's (mch_1) ports in serve answer,
// any other dial fails, and reading the listing again finds nothing new.
func newVPNTest(t *testing.T, serve map[int]func() (net.Conn, error)) *vpnTest {
	t.Helper()
	c := testCore(t)
	vpnLink, appLink := pipe.New("", "", vpnMTU)
	v, err := c.newStack(vpnLink, &session{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.close)
	x := &vpnTest{t: t, c: c, v: v, app: appStack(t, appLink)}
	v.gateway.dialMachine = func(_ context.Context, _ string, port int) (net.Conn, error) {
		x.mu.Lock()
		x.dialed = append(x.dialed, port)
		x.mu.Unlock()
		if dial, ok := serve[port]; ok {
			return dial()
		}
		return nil, errors.New("machine not reachable")
	}
	v.listing.refresh = func(context.Context) error { x.count(); return nil }
	return x
}

func (x *vpnTest) count() { x.mu.Lock(); x.refreshes++; x.mu.Unlock() }

func (x *vpnTest) refreshCount() int { x.mu.Lock(); defer x.mu.Unlock(); return x.refreshes }

func (x *vpnTest) dials() []int {
	x.mu.Lock()
	defer x.mu.Unlock()
	d := x.dialed
	x.dialed = nil
	return d
}

func (x *vpnTest) dial(ctx context.Context, port uint16) (*gonet.TCPConn, error) {
	return gonet.DialContextTCP(ctx, x.app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{100, 127, 1, 7}), Port: port}, ipv4.ProtocolNumber)
}

func (x *vpnTest) connect(port uint16) *gonet.TCPConn {
	x.t.Helper()
	ctx, cancel := context.WithTimeout(x.t.Context(), 10*time.Second)
	defer cancel()
	conn, err := x.dial(ctx, port)
	if err != nil {
		x.t.Fatalf("port %d: %v", port, err)
	}
	return conn
}

func (x *vpnTest) read(port uint16) string {
	x.t.Helper()
	conn := x.connect(port)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	got, _ := io.ReadAll(conn)
	return string(got)
}

func (x *vpnTest) refusedPromptly(port uint16) {
	x.t.Helper()
	ctx, cancel := context.WithTimeout(x.t.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	conn, err := x.dial(ctx, port)
	if err == nil {
		_ = conn.Close()
		x.t.Fatalf("port %d: connected; want refused", port)
	}
	if took := time.Since(start); !strings.Contains(err.Error(), "refused") || took > 3*time.Second {
		x.t.Fatalf("port %d: %v after %v; want a prompt refusal", port, err, took)
	}
}

// get fetches https://<machine address>/ with sni in the hello ("" names nothing, as a browser's for an address).
func (x *vpnTest) get(sni string) (int, string) {
	x.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return x.dial(ctx, 443) },
		TLSClientConfig:   &tls.Config{ServerName: sni, InsecureSkipVerify: true}, //nolint:gosec // the hop under test is the VPN's
		DisableKeepAlives: true,
	}}
	host := sni
	if host == "" {
		host = "100.127.1.7"
	}
	response, err := client.Get("https://" + host + "/")
	if err != nil {
		x.t.Fatalf("https://%s/: %v", host, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

// getHTTP fetches http://<host>/ through the machine address's port 80.
func (x *vpnTest) getHTTP(host string) (int, string) {
	x.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return x.dial(ctx, 80) },
		DisableKeepAlives: true,
	}}
	response, err := client.Get("http://" + host + "/")
	if err != nil {
		x.t.Fatalf("http://%s/: %v", host, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

// slotsReturned waits for every flow and machine slot to be handed back.
func (x *vpnTest) slotsReturned() {
	x.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		x.v.guard.mu.Lock()
		active := len(x.v.guard.active)
		x.v.guard.mu.Unlock()
		if active == 0 && len(x.v.flows) == 0 {
			return
		}
		if time.Now().After(deadline) {
			x.t.Fatalf("%d machines still hold slots, %d flows still held", active, len(x.v.flows))
		}
	}
}

// answering is a machine port that sends text and closes.
func answering(text string) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		machine, app := net.Pipe()
		go func() { _, _ = io.WriteString(machine, text); _ = machine.Close() }()
		return app, nil
	}
}

// listMachinePorts is a fresh listing in which homelab (mch_1) serves ports, with its front desk on 9000.
func listMachinePorts(c *Core, ports ...int) {
	var services []api.MachineServicePort
	for _, port := range ports {
		services = append(services, api.MachineServicePort{Port: port})
	}
	c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7"}},
		[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "Homelab", Services: services, ExpiresAt: time.Now().Add(time.Hour), FrontDesks: []wire.WorkspaceFrontDesk{{FrontDesk: api.FrontDesk{Port: 9000}}}}},
		"example.test")
}

// appStack is another app on the device: its own TCP stack at 10.0.0.2 whose packets reach the VPN over link.
func appStack(t *testing.T, link stack.LinkEndpoint) *stack.Stack {
	t.Helper()
	st := stack.New(stack.Options{NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol}, TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4}})
	t.Cleanup(st.Close)
	if err := st.CreateNIC(1, link); err != nil {
		t.Fatal(err)
	}
	address := tcpip.ProtocolAddress{Protocol: ipv4.ProtocolNumber, AddressWithPrefix: tcpip.AddrFrom4([4]byte{10, 0, 0, 2}).WithPrefix()}
	if err := st.AddProtocolAddress(1, address, stack.AddressProperties{}); err != nil {
		t.Fatal(err)
	}
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})
	return st
}
