//go:build linux

package appcore

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"golang.org/x/net/dns/dnsmessage"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

// With an exit node the VPN takes every public address and nothing of the network the device is on.
func TestVPNRoutes(t *testing.T) {
	if got := vpnRoutes(false); !slices.Equal(got, []string{"100.127.0.0/16"}) {
		t.Fatalf("routes without an exit node: %v", got)
	}
	var routes []netip.Prefix
	for _, route := range vpnRoutes(true) {
		routes = append(routes, netip.MustParsePrefix(route))
	}
	for addr, want := range map[string]bool{"1.1.1.1": true, "8.8.8.8": true, "11.0.0.1": true, "100.63.255.255": true, "100.128.0.1": true, "172.32.0.1": true, "192.167.1.1": true, "198.18.0.1": true, "223.255.255.254": true, "2606:4700::1": true, "100.127.1.7": true,
		"10.1.2.3": false, "100.64.0.1": false, "127.0.0.1": false, "169.254.1.1": false, "172.16.0.1": false, "172.31.255.255": false, "192.168.1.1": false, "224.0.0.251": false, "255.255.255.255": false, "0.0.0.1": false, "fd00::1": false, "fe80::1": false} {
		if got := slices.ContainsFunc(routes, func(p netip.Prefix) bool { return p.Contains(netip.MustParseAddr(addr)) }); got != want {
			t.Errorf("%s routed %v, want %v (%v)", addr, got, want, routes)
		}
	}
}

func TestExitNamesReuseTheOldest(t *testing.T) {
	var names exitNames
	first := names.address("a.example.test")
	if again := names.address("a.example.test"); again != first || !exitNamePrefix.Contains(first) {
		t.Fatalf("a name moved: %v then %v", first, again)
	}
	if name, ok := names.name(first); !ok || name != "a.example.test" {
		t.Fatalf("%v is %q", first, name)
	}
	names.next = maxExitNames - 1
	names.names = append(names.names, make([]string, maxExitNames-2)...)
	last := names.address("z.example.test")
	if name, _ := names.name(last); name != "z.example.test" || !exitNamePrefix.Contains(last) {
		t.Fatalf("the last slot %v is %q", last, name)
	}
	if reused := names.address("b.example.test"); reused != first {
		t.Fatalf("the oldest address was not reused: %v, want %v", reused, first)
	}
	if name, _ := names.name(first); name != "b.example.test" {
		t.Fatalf("%v is still %q", first, name)
	}
	if _, ok := names.name(netip.MustParseAddr("198.19.200.1")); ok {
		t.Fatal("an address nobody asked for has a name")
	}
}

// A public name goes through the exit node by name, whatever the state of that machine; names of this network do not.
func TestExitNodeCarriesPublicNames(t *testing.T) {
	x := newVPNTest(t, nil)
	set := func(online, offered bool) {
		var where []string
		if offered {
			where = []string{"personal"}
		}
		x.c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", Online: online, AssignedIP: "127.100.1.7"}},
			[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "Homelab", ExpiresAt: time.Now().Add(time.Hour), ExitNode: offered, ExitWorkspaces: where}}, "example.test")
	}
	set(true, true)
	ask := func(name string, kind dnsmessage.Type) (netip.Addr, dnsmessage.RCode) {
		t.Helper()
		query, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: 7}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name + "."), Type: kind, Class: dnsmessage.ClassINET}}}).Pack()
		if err != nil {
			t.Fatal(err)
		}
		var answer dnsmessage.Message
		if err := answer.Unpack(x.v.dns.answer(t.Context(), query, "udp")); err != nil {
			t.Fatal(err)
		}
		if len(answer.Answers) == 0 {
			return netip.Addr{}, answer.RCode
		}
		return netip.AddrFrom4(answer.Answers[0].Body.(*dnsmessage.AResource).A), answer.RCode
	}
	if addr, code := ask("www.example.org", dnsmessage.TypeA); addr.IsValid() || code != dnsmessage.RCodeServerFailure { // no upstream in tests
		t.Fatalf("without an exit node a public name was answered here: %v %v", addr, code)
	}
	if err := exitnode.Save(x.c.exitPath(), exitnode.Selection{MachineID: "mch_1", Alias: "Homelab", Workspace: "personal", SelectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	addr, _ := ask("www.example.org", dnsmessage.TypeA)
	if !exitNamePrefix.Contains(addr) {
		t.Fatalf("www.example.org is %v", addr)
	}
	if none, code := ask("www.example.org", dnsmessage.TypeAAAA); none.IsValid() || code != dnsmessage.RCodeSuccess {
		t.Fatalf("AAAA: %v %v", none, code)
	}
	for _, name := range []string{"_8443._https.example.org", "foo_bar.example.org"} { // no upstream here: asking one is a failure
		if none, code := ask(name, dnsmessage.TypeA); none.IsValid() || code != dnsmessage.RCodeSuccess {
			t.Fatalf("%s left the exit node: %v %v", name, none, code)
		}
	}
	if local, code := ask("router.lan", dnsmessage.TypeA); local.IsValid() || code != dnsmessage.RCodeServerFailure {
		t.Fatalf("a name of this network went to the exit node: %v %v", local, code)
	}
	if machine, _ := ask("homelab.example.test", dnsmessage.TypeA); machine != netip.MustParseAddr("100.127.1.7") {
		t.Fatalf("a machine's name is %v", machine)
	}

	real := x.v.gateway.dialExit
	var asked string
	x.v.gateway.dialExit = func(_ context.Context, host string, _ uint16) (net.Conn, error) {
		asked = host
		app, site := net.Pipe()
		go func() { _, _ = io.WriteString(site, "hello"); _ = site.Close() }()
		return app, nil
	}
	dial := func(addr netip.Addr) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		conn, err := gonet.DialContextTCP(ctx, x.app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(addr.As4()), Port: 443}, ipv4.ProtocolNumber)
		if err != nil {
			return "", err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(conn)
		return string(got), nil
	}
	if got, err := dial(addr); err != nil || got != "hello" || asked != "www.example.org" {
		t.Fatalf("through the exit node: %q %v, asked for %q", got, err, asked)
	}
	if got, err := dial(netip.MustParseAddr("93.184.216.34")); err != nil || got != "hello" || asked != "93.184.216.34" {
		t.Fatalf("a bare public address: %q %v, asked for %q", got, err, asked)
	}
	x.v.gateway.dialExit = real
	for name, state := range map[string][2]bool{"offline": {false, true}, "not_allowed": {true, false}} {
		set(state[0], state[1])
		if got := x.c.vpnState()["exit"].(map[string]any)["state"]; got != name {
			t.Errorf("exit state %v, want %s", got, name)
		}
		if _, err := dial(addr); err == nil {
			t.Errorf("%s exit node: the connection was not refused", name)
		} else if _, err := real(t.Context(), "www.example.org", 443); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s exit node: %v", name, err)
		}
	}
	for deadline := time.Now().Add(5 * time.Second); x.refreshCount() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if got := x.refreshCount(); got != 1 { // the second refusal came within inventoryRefresh
		t.Errorf("the refused connections read the machines %d times, want once", got)
	}
}

// With the app in the background only a failed connection tells that the exit node went away or came back; a site that
// does not answer through a working exit node says nothing about it.
func TestAFailingExitNodeReadsTheMachinesAgain(t *testing.T) {
	x := newVPNTest(t, nil)
	for i, step := range []struct {
		err  error
		wait time.Duration
		want int
	}{
		{errors.Join(errors.New("dial"), lanroute.ErrPortClosed), 0, 0},
		{&lanroute.Refusal{Err: lanroute.ErrOffline}, 0, 1},
		{context.DeadlineExceeded, 0, 1},
		{context.DeadlineExceeded, inventoryRefresh, 2},
	} {
		x.v.dns.lastRefresh = x.v.dns.lastRefresh.Add(-step.wait)
		x.v.exitFailed(step.err)
		if got := x.refreshCount(); got != step.want {
			t.Errorf("step %d (%v): the machines were read %d times, want %d", i, step.err, got, step.want)
		}
	}
}
