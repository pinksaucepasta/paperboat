package daemoncmd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// serviceNameClientFake is the guard of the coordinator tests with services: every listener of one service gets one
// claimed address (the preferred one, or 127.100.128.1 when the preferred one is not in the /17).
type serviceNameClientFake struct {
	coordinatorNameClient
	smu      sync.Mutex
	acquired []string // service:port@address
	claimed  []string
}

func (c *serviceNameClientFake) Status(ctx context.Context) (machineguard.RuntimeStatus, error) {
	status, err := c.coordinatorNameClient.Status(ctx)
	status.Features = []string{machineguard.FeatureAddressClaims, machineguard.FeatureServices}
	return status, err
}

func (c *serviceNameClientFake) AcquireService(ctx context.Context, _, service, hostname string, preferred netip.Addr, port int) (net.Listener, netip.Addr, error) {
	listener, err := c.Acquire(ctx, hostname, preferred, port)
	if preferred.As4()[2] < 128 || preferred.As4()[3] == 0 {
		preferred = netip.MustParseAddr("127.100.128.1")
	}
	c.smu.Lock()
	c.acquired = append(c.acquired, service+":"+strconv.Itoa(port)+"@"+preferred.String())
	c.smu.Unlock()
	return listener, preferred, err
}

func (c *serviceNameClientFake) ReplaceServiceClaims(_ context.Context, _ string, services []string) error {
	c.smu.Lock()
	defer c.smu.Unlock()
	c.claimed = slices.Clone(services)
	return nil
}

// A published LAN host service gets one listener per known port at one claimed address and its
// <service>.<machine>.<domain> name; a connection is forwarded with DialService to (machine, service, port); a
// service with no ports yet listens nowhere; withdrawing the service closes its listeners.
func TestCoordinatorServesPublishedServicesPerPort(t *testing.T) {
	names := &serviceNameClientFake{}
	dialed := make(chan string, 4)
	coordinator, err := NewCoordinator(CoordinatorConfig{
		AccountID: "acct", NameClient: names, ReconcileTimeout: 5 * time.Second,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("not a machine") },
		DialService: func(_ context.Context, machine, service string, port int) (net.Conn, error) {
			dialed <- machine + "/" + service + ":" + strconv.Itoa(port)
			return nil, errors.New("dial recorded")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator.ctx = t.Context()
	coordinator.claimServices = []string{"svc_nas", "svc_cam", "svc_new"}
	peer := &daemonrpc.PeerUpdate{PeerId: "m_home", Alias: "Home", AssignedIp: "127.100.1.22", Approved: true, Online: true, Services: []daemonrpc.ServiceUpdate{
		{ID: "svc_nas", Name: "nas", Address: "127.100.130.7", Ports: "22,445"},
		{ID: "svc_cam", Name: "cam", Address: "127.100.1.9", Ports: "554"}, // not a /17 address: the guard picks one
		{ID: "svc_new", Name: "new", Address: "127.100.130.8", Ports: ""},  // no ports yet
		{ID: "svc_bad", Name: "bad", Ports: "all"},                         // not a known port list
	}}
	if err := coordinator.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	names.smu.Lock()
	acquired, claimed := slices.Clone(names.acquired), slices.Clone(names.claimed)
	names.smu.Unlock()
	slices.Sort(acquired)
	if want := []string{"svc_cam:554@127.100.128.1", "svc_nas:22@127.100.130.7", "svc_nas:445@127.100.130.7"}; !slices.Equal(acquired, want) {
		t.Fatalf("acquired %v, want %v", acquired, want)
	}
	if !slices.Equal(claimed, []string{"svc_nas", "svc_cam", "svc_new"}) {
		t.Fatalf("claims %v", claimed)
	}
	names.mu.Lock()
	nas, cam := names.names["nas.home."+testBrowserDomain], names.names["cam.home."+testBrowserDomain]
	_, empty := names.names["new.home."+testBrowserDomain]
	address := names.addresses[445]
	names.mu.Unlock()
	if nas != netip.MustParseAddr("127.100.130.7") || cam != netip.MustParseAddr("127.100.128.1") || empty {
		t.Fatalf("names nas=%v cam=%v new=%v", nas, cam, empty)
	}
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case got := <-dialed:
		if got != "m_home/svc_nas:445" {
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

// A guard without FeatureServices serves no services (and is never asked for them).
func TestCoordinatorSkipsServicesWithoutGuardSupport(t *testing.T) {
	names := &coordinatorNameClient{}
	coordinator, err := NewCoordinator(CoordinatorConfig{
		AccountID: "acct", NameClient: names, ReconcileTimeout: 5 * time.Second,
		DialMachine: func(context.Context, string, int) (net.Conn, error) { return nil, errors.New("unused") },
		DialService: func(context.Context, string, string, int) (net.Conn, error) { return nil, errors.New("unused") },
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator.ctx = t.Context()
	peer := &daemonrpc.PeerUpdate{PeerId: "m", Alias: "home", AssignedIp: "127.100.1.22", Approved: true, Online: true, Services: []daemonrpc.ServiceUpdate{{ID: "s", Name: "nas", Ports: "22"}}}
	if err := coordinator.replaceGuardedRoutes(t.Context(), []*daemonrpc.PeerUpdate{peer}); err != nil {
		t.Fatal(err)
	}
	if names.acquires != 0 || len(coordinator.routes) != 0 {
		t.Fatalf("acquires=%d routes=%d", names.acquires, len(coordinator.routes))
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
	for _, value := range []string{"all", "0", "65536", "80,22", "22,22", "22,23", "22-22", "30-20", " 22", "022", "22,", ",22", "a", "22-", "1,3,5,7,9,11,13,15,17,19,21,23,25,27,29,31,33,35,37,39,41,43,45,47,49,51,53,55,57,59,61,63,65"} {
		if _, err := parsePorts(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
	wide, _ := parsePorts("1000-9000")
	if got := wide.ports(maxServicePorts); len(got) != maxServicePorts || got[0] != 1000 {
		t.Fatalf("wide range: %d ports from %d", len(got), got[0])
	}
}
