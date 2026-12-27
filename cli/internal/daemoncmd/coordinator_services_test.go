package daemoncmd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
)

// A published LAN host service gets one listener per known port at one claimed address and its
// <service>.<machine>.<domain> name; a connection is forwarded with DialService to (service, port); a
// service with no ports yet listens nowhere; withdrawing the service closes its listeners.
func TestCoordinatorServesPublishedServicesPerPort(t *testing.T) {
	names := &coordinatorNameClient{}
	dialed := make(chan string, 4)
	var moved map[string]string
	coordinator, err := NewCoordinator(CoordinatorConfig{
		AccountID: "acct", NameClient: names, ReconcileTimeout: 5 * time.Second,
		DialMachine:   func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("not a machine") },
		ServicesMoved: func(now map[string]string) { moved = now },
		DialService: func(_ context.Context, service string, port uint16) (net.Conn, error) {
			dialed <- service + ":" + strconv.Itoa(int(port))
			return nil, errors.New("dial recorded")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator.ctx = t.Context()
	peer := &daemonrpc.PeerUpdate{PeerId: "m_home", Alias: "Home", AssignedIp: "127.100.1.22", Approved: true, Online: true, Services: []daemonrpc.ServiceUpdate{
		{ID: "svc_nas", Name: "nas", Names: []string{"nas.home"}, Address: "127.100.130.7", Ports: "22,445"},
		{ID: "svc_cam", Name: "cam", Names: []string{"cam.home"}, Address: "127.100.1.9", Ports: "554"}, // not a /17 address: the guard picks one (the fake echoes)
		{ID: "svc_new", Name: "new", Names: []string{"new.home"}, Address: "127.100.130.8", Ports: ""},  // no ports yet
		{ID: "svc_bad", Name: "bad", Names: []string{"bad.home"}, Ports: "all"},                         // not a known port list
		{ID: "svc_num", Name: "123", Address: "127.100.130.9", Ports: "22"},                             // a port, not a name: left out alone
		{ID: "svc_tv", Name: "tv", Address: "127.100.130.11", Ports: "8096", Names: []string{"tv", "tv.home"}},
		{ID: "svc_web", Name: "web", Names: []string{"web", "web.tv", "web.tv.home"}, Port: 8000}, // an app on another device: a name for browsers alone
		{ID: "svc_und", Name: "my_db", Names: []string{"my_db.home"}, Address: "127.100.130.10", Ports: "22"},
	}}
	if err := coordinator.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	names.mu.Lock()
	acquires := names.acquires
	nas, cam := names.names["nas.home."+testBrowserDomain], names.names["cam.home."+testBrowserDomain]
	_, empty := names.names["new.home."+testBrowserDomain]
	tv, long := names.names["tv."+testBrowserDomain], names.names["tv.home."+testBrowserDomain]
	address := names.addresses[445]
	for name := range names.names {
		if strings.HasPrefix(name, "web.") {
			t.Errorf("%s has an address", name)
		}
	}
	names.mu.Unlock()
	// nas 22 and 445, tv 8096, cam 554 (the fake guard echoes the preferred address; the real one claims a /17 one).
	if tv != netip.MustParseAddr("127.100.130.11") || long != tv {
		t.Fatalf("tv is %v, and %v under its machine", tv, long)
	}
	if acquires != 4 || nas != netip.MustParseAddr("127.100.130.7") || cam != netip.MustParseAddr("127.100.128.0") || empty {
		t.Fatalf("acquires=%d names nas=%v cam=%v new=%v", acquires, nas, cam, empty)
	}
	if len(moved) != 1 || moved["svc_cam"] != "127.100.128.0" {
		t.Fatalf("moved = %v, want only cam, at the address it is served on", moved)
	}
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case got := <-dialed:
		if got != "svc_nas:445" {
			t.Fatalf("dialed %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the service connection was not forwarded")
	}
	peer.Services = nil
	if err := coordinator.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	coordinator.mu.Lock()
	left := len(coordinator.routes)
	coordinator.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d routes left after the services were withdrawn", left)
	}
	if _, err := net.DialTimeout("tcp", address, time.Second); err == nil {
		t.Fatal("a withdrawn service still listens")
	}
}

// The server's canonical port list is the only form read; "all" and any other spelling are refused, and a wide range
// listens on its lowest ports only.
func TestParsePorts(t *testing.T) {
	for value, want := range map[string][]int{"": nil, "22": {22}, "22,80,8000-8002": {22, 80, 8000, 8001, 8002}, "1-3,65535": {1, 2, 3, 65535}} {
		set, err := parsePorts(value)
		if err != nil || !slices.Equal(set.ports(100), want) {
			t.Errorf("%q: %v %v", value, set.ports(100), err)
		}
	}
	var odd []string
	for port := range maxPortRanges + 1 {
		odd = append(odd, strconv.Itoa(2*port+1))
	}
	for _, value := range []string{"all", "0", "65536", "80,22", "22,22", "22,23", "22-22", "30-20", " 22", "022", "22,", ",22", "a", "22-", strings.Trim(strings.Join(odd, ","), ",")} {
		if _, err := parsePorts(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
	wide, _ := parsePorts("1000-9000")
	if got := wide.listened(maxServicePorts); len(got) != maxServicePorts || got[0] != 1000 || !slices.Contains(got, 8080) {
		t.Fatalf("wide range: %d ports from %d, want the web ports among them", len(got), got[0])
	}
}

// A rule that names one service ("Allow others") gives nothing on its machine: the member's own list does not hold the
// machine, and the computer left the service out. It serves that service, by address and name, and no port of the machine.
func TestCoordinatorServesAServiceOfAMachineNotListed(t *testing.T) {
	names := &coordinatorNameClient{}
	c, err := NewCoordinator(CoordinatorConfig{AccountID: "acct", NameClient: names, ReconcileTimeout: 5 * time.Second,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, net.ErrClosed },
		DialService: func(context.Context, string, uint16) (net.Conn, error) { return nil, net.ErrClosed }})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx, c.cancel = context.WithCancel(t.Context())
	defer c.Stop()
	shared := []api.MachineServicesMachine{{MachineID: "m_team", Alias: "lab", ExpiresAt: time.Now().Add(time.Hour), Services: []api.MachineServicePort{{Port: 8080}},
		LANServices: []api.LANService{{ID: "svc_nas", Name: "nas", Names: []string{"nas.lab"}, Kind: "host", Address: "127.100.130.7", Ports: "22", Workspaces: []string{"team-a"}}}}}
	workspace := "team-a"
	routes := func(services []api.MachineServicesMachine) (keys []string) {
		t.Helper()
		if err := c.ApplyNamedMachines(t.Context(), []api.UserMachine{}, services, daemonrpc.MachineNames{Owner: map[string]string{}, Workspace: workspace}); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		for key := range c.routes {
			keys = append(keys, key)
		}
		return keys
	}
	if got, want := routes(shared), serviceRouteKey("m_team", "svc_nas", "nas.lab."+testBrowserDomain, 22, false); len(got) != 1 || got[0] != want {
		t.Errorf("routes = %q, want only %q", got, want)
	}
	status, err := c.rpcBackend.GetStatus(t.Context())
	if err != nil || len(status.Peers) != 0 {
		t.Errorf("pb status lists %+v, %v; want no machine", status, err)
	}
	workspace = "personal" // names are the selected workspace's; the address stays
	if got := routes(shared); len(got) != 1 {
		t.Errorf("routes = %q with another workspace selected", got)
	}
	if c.names.Owner["lab"] != "" {
		t.Error("another workspace's machine has a name")
	}
	if got := routes(nil); len(got) != 0 {
		t.Errorf("routes = %q after the rule was removed", got)
	}
}
