package lanroute

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

type testExit struct{}

func (testExit) Selected() (string, string) { return "machine_exit", "team-a" }
func (testExit) Routes(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err != nil || !addr.IsPrivate()
}
func (testExit) PAC() string      { return "  return proxy;\n" }
func (testExit) Unusable() error  { return nil }
func (testExit) Direct() []string { return nil }
func (testExit) Off(string) bool  { return false }

func testRouter() *Router {
	r := NewRouter(nil)
	r.SetServices([]Service{
		{ID: "svc_nas", MachineID: "machine_home", Machine: "home", Hosts: []string{"NAS.home.example.test."}, Kind: "host", Target: "192.168.1.5"},
		{ID: "svc_new", MachineID: "machine_home", Hosts: []string{"new.home.example.test"}, Kind: "host", Target: "printer.lan.example.test"},
		{ID: "svc_lan", MachineID: "machine_home", Machine: "home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "192.168.0.0/16",
			LANIPs: map[string]string{"127.100.128.9": "192.168.1.5", "127.100.128.10": "192.168.3.4"}},
		{ID: "svc_cams", MachineID: "machine_home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "192.168.7.0/24"},
		{ID: "svc_v6", MachineID: "machine_home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "fd00:1::/48"},
		{ID: "svc_office", MachineID: "machine_office", Machine: "office", Hosts: []string{"office.example.test"}, Kind: "subnet", Target: "192.168.0.0/16"},
		{ID: "svc_unnamed", MachineID: "machine_twin", Machine: "twin", Kind: "subnet", Target: "10.9.0.0/24",
			LANIPs: map[string]string{"127.100.128.11": "10.9.0.7", "127.100.128.12": "10.9.1.7"}},
		// Left out: a range that is not canonical or blocked, a host with no target, a name a browser would refuse, a
		// numeric name, no ID.
		{ID: "svc_loop", MachineID: "machine_home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "127.0.0.0/16",
			LANIPs: map[string]string{"127.100.128.13": "127.0.0.1"}},
		{ID: "svc_ll", MachineID: "machine_home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "169.254.0.0/16"},
		{ID: "svc_bad1", MachineID: "machine_home", Hosts: []string{"home.example.test"}, Kind: "subnet", Target: "10.1.2.3/16"},
		{ID: "svc_under", MachineID: "machine_home", Hosts: []string{"my_db.home.example.test"}, Kind: "host", Target: "10.0.0.9"},
		{ID: "svc_num", MachineID: "machine_home", Hosts: []string{"2130706433"}, Kind: "host", Target: "10.0.0.9"},
		{ID: "svc_bad2", MachineID: "machine_home", Hosts: []string{"bad.home.example.test"}, Kind: "host"},
		{MachineID: "machine_home", Hosts: []string{"noid.home.example.test"}, Kind: "host", Target: "10.0.0.9"},
	})
	return r
}

func TestResolveTakesPublishedNamesAndNeverABareAddress(t *testing.T) {
	r := testRouter()
	cases := []struct {
		host string
		port uint16
		want Target
		err  error
	}{
		{"nas.home.example.test", 8080, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_nas", Address: "192.168.1.5:8080"}, nil},
		{"NAS.home.example.test.", 61000, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_nas", Address: "192.168.1.5:61000"}, nil}, // any port
		{"new.home.example.test", 80, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_new", Address: "printer.lan.example.test:80"}, nil},
		{"192.168.3.4.home.example.test", 22, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_lan", Address: "192.168.3.4:22"}, nil},
		{"192.168.7.9.home.example.test", 554, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_cams", Address: "192.168.7.9:554"}, nil}, // most specific
		{"192.168.3.4.office.example.test", 22, Target{Kind: KindLANService, MachineID: "machine_office", ServiceID: "svc_office", Address: "192.168.3.4:22"}, nil},
		{"fd00-0001-0000-0000-0000-0000-0000-0005.home.example.test", 22, Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_v6", Address: "[fd00:1::5]:22"}, nil},
		{"192.168.3.4", 443, Target{}, ErrNotRouted}, // the same address can exist on this computer's own network
		{"fd00:1::5", 22, Target{}, ErrNotRouted},
		{"10.9.0.4.home.example.test", 22, Target{}, ErrNotRouted}, // another machine's range
		{"127.0.0.1.home.example.test", 22, Target{}, ErrNotRouted},
		{"169.254.169.254.home.example.test", 80, Target{}, ErrNotRouted},
		{"127.0.0.1", 5432, Target{}, ErrNotRouted},
		{"my_db.home.example.test", 22, Target{}, ErrNotRouted},
		{"2130706433", 22, Target{}, ErrNotRouted},
		{"other.home.example.test", 22, Target{}, ErrNotRouted},
		{"bad.home.example.test", 22, Target{}, ErrNotRouted},
		{"nas home", 22, Target{}, ErrNotRouted},
	}
	for _, c := range cases {
		got, err := r.Resolve(c.host, c.port)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Resolve(%q, %d) = %+v, %v; want %+v, %v", c.host, c.port, got, err, c.want, c.err)
		}
	}
}

// A published host is also reached by its Paperboat address under its own machine's name, never under another's.
func TestResolveTakesAPaperboatAddressUnderItsMachine(t *testing.T) {
	services := []api.MachineServicesMachine{
		{MachineID: "m_1", Alias: "Home", LANServices: []api.LANService{
			{ID: "svc_nas", Kind: "host", Target: "nas.lan.example.test", Address: "127.100.128.5"},
			{ID: "svc_lan", Kind: "subnet", Target: "192.168.1.0/24", Hosts: []api.SubnetHost{{IP: "192.168.1.50", Address: "127.100.128.6"}}}}},
		{MachineID: "m_2", Alias: "twin", LANServices: []api.LANService{{ID: "svc_tv", Kind: "host", Target: "192.168.1.7", Address: "127.100.128.7"}}},
	}
	r := NewRouter(nil)
	r.SetServices(FromSnapshot(services, map[string]string{"home": "m_1"}, nil, "example.test"))
	for host, want := range map[string]Target{
		"127.100.128.5.home.example.test": {Kind: KindLANService, MachineID: "m_1", ServiceID: "svc_nas", Address: "nas.lan.example.test:22"},
		"127.100.128.6.HOME.example.test": {Kind: KindLANService, MachineID: "m_1", ServiceID: "svc_lan", Address: "192.168.1.50:22"},
		"127.100.128.7.home.example.test": {}, "127.100.128.9.home.example.test": {}, "127.100.128.7.twin.example.test": {}, "127.100.128.5.example.test": {}, "127.100.128.5": {},
	} {
		got, err := r.Resolve(host, 22)
		if got != want || (err == nil) != (want != Target{}) || err != nil && !errors.Is(err, ErrNotRouted) {
			t.Errorf("%s = %+v, %v; want %+v", host, got, err, want)
		}
	}
}

// The snapshot leaves out what an offline machine publishes and what a rule blocks; their names say so.
func TestResolveSaysOfflineAndBlocked(t *testing.T) {
	r := testRouter()
	r.SetExit(testExit{})
	r.SetRefused(map[string]string{"attic.example.test": "Attic"}, nil, map[string]bool{"secret.home.example.test": true})
	for host, want := range map[string]error{"nas.attic.example.test": ErrOffline, "192.168.1.50.attic.example.test": ErrOffline, "secret.home.example.test": ErrBlocked, "nas.home.example.test": nil} {
		if _, err := r.Resolve(host, 22); !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", host, err, want)
		}
	}
}

func TestOfflineNames(t *testing.T) {
	r := testRouter()
	r.SetRefused(map[string]string{"attic.example.test": "Attic"}, map[string]string{"cam.example.test": "Attic"}, nil)
	r.SetOfflinePorts(map[string]string{"wiki.example.test": "Attic"})
	for name, offline := range map[string]bool{"attic.example.test": true, "8000.attic.example.test": true, "cam.example.test": true, "wiki.example.test": true, "nas.home.example.test": false, "other.example.test": false} {
		if got := r.Offline(name); (got != nil) != offline {
			t.Errorf("%s: %v", name, got)
		}
	}
	machines, short := r.OfflineNames()
	if !slices.Equal(machines, []string{"attic.example.test"}) || !slices.Equal(short, []string{"cam.example.test", "wiki.example.test"}) {
		t.Errorf("offline names = %v, %v", machines, short)
	}
	if slices.Contains(r.Short(), "wiki") {
		t.Error("a published app is listed as a host")
	}
}

func TestResolveFallsThroughToExitOnlyWhereTheRuleSays(t *testing.T) {
	r := testRouter()
	if _, err := r.Resolve("example.org", 443); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("no exit node: %v", err)
	}
	r.SetExit(testExit{})
	got, err := r.Resolve("Example.org", 443)
	if err != nil || got != (Target{Kind: KindExit, MachineID: "machine_exit", Workspace: "team-a", Address: "example.org:443"}) {
		t.Fatalf("exit = %+v, %v", got, err)
	}
	if _, err := r.Resolve("172.16.0.1", 80); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("the exit rule refuses private addresses: %v", err)
	}
	if routes, _ := r.LANRoutes(t.Context()); routes.ExitNode != "team-a/machine_exit" {
		t.Fatalf("exit node %q", routes.ExitNode)
	}
	r.dial = func(context.Context, Target) (net.Conn, error) { conn, _ := net.Pipe(); return conn, nil }
	for host, want := range map[string]string{"example.org": "team-a/machine_exit", "nas.home.example.test": ""} {
		conn, err := r.OpenLAN(t.Context(), host, 443)
		if err != nil {
			t.Fatal(err)
		}
		node := ""
		if through, ok := conn.(interface{ ExitNode() string }); ok {
			node = through.ExitNode()
		}
		if _ = conn.Close(); node != want {
			t.Fatalf("a stream to %s names exit node %q", host, node)
		}
	}
	// A published service still wins over the exit node.
	if got, _ := r.Resolve("nas.home.example.test", 80); got.Kind != KindLANService {
		t.Fatalf("service = %+v", got)
	}
	r.SetExit(nil)
	if _, err := r.Resolve("example.org", 443); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("exit off: %v", err)
	}
}

func TestOpenServiceTakesAServiceOrASubnetHost(t *testing.T) {
	r := testRouter()
	var got Target
	r.dial = func(_ context.Context, target Target) (net.Conn, error) {
		got = target
		return nil, errors.Join(ErrNotAnswering, errors.New("remote: connection refused"))
	}
	for id, want := range map[string]Target{
		"svc_nas":                               {Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_nas", Address: "192.168.1.5:22"},
		HostID("svc_lan", "127.100.128.10"):     {Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_lan", Address: "192.168.3.4:22"},
		HostID("svc_unnamed", "127.100.128.11"): {Kind: KindLANService, MachineID: "machine_twin", ServiceID: "svc_unnamed", Address: "10.9.0.7:22"}, // machines sharing a name
		HostID("svc_unnamed", "127.100.128.12"): {},                                                                                                  // outside the range
		HostID("svc_loop", "127.100.128.13"):    {},
		HostID("svc_nas", "127.100.128.14"):     {}, // a host service is one host
		"svc_lan":                               {}, "svc_lan/": {}, "svc_gone": {},
	} {
		got = Target{}
		_, err := r.OpenService(t.Context(), id, 22)
		if got != want || want == (Target{}) && !errors.Is(err, ErrNotPublished) || want != (Target{}) && !errors.Is(err, ErrNotAnswering) {
			t.Errorf("%s: dialed %+v, %v; want %+v", id, got, err, want)
		}
	}
}

func TestOpenLANDialsTheResolvedTarget(t *testing.T) {
	r := testRouter()
	if _, err := r.OpenLAN(context.Background(), "nas.home.example.test", 22); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no dialer: %v", err)
	}
	var got Target
	r.dial = func(_ context.Context, target Target) (net.Conn, error) {
		got = target
		client, server := net.Pipe()
		_ = server.Close()
		return client, nil
	}
	conn, err := r.OpenLAN(context.Background(), "192.168.3.4.home.example.test", 80)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if got != (Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_lan", Address: "192.168.3.4:80"}) {
		t.Fatalf("target = %+v", got)
	}
	got = Target{}
	if _, err := r.OpenLAN(context.Background(), "172.16.0.1", 80); !errors.Is(err, ErrNotRouted) || got != (Target{}) {
		t.Fatalf("unrouted dialed %+v: %v", got, err)
	}
}

// UDP goes where TCP to the same name and port goes, and nowhere else.
func TestOpenPacketsTakesTheTargetOfATCPDial(t *testing.T) {
	r := testRouter()
	if _, err := r.OpenLANPackets(context.Background(), "nas.home.example.test", 53, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no dialer: %v", err)
	}
	var got Target
	refused := error(ErrNoAccess)
	r.WithPackets(func(_ context.Context, target Target, _ udpflow.Handler) (udplink.Packets, error) {
		got = target
		return nil, refused
	})
	want := Target{Kind: KindLANService, MachineID: "machine_home", ServiceID: "svc_nas", Address: "192.168.1.5:53"}
	var refusal *Refusal
	if _, err := r.OpenLANPackets(context.Background(), "nas.home.example.test", 53, nil); got != want || !errors.As(err, &refusal) || !errors.Is(err, ErrNoAccess) {
		t.Fatalf("by name: %+v %v", got, err)
	}
	got = Target{}
	if _, err := r.OpenServicePackets(context.Background(), "svc_nas", 53, nil); got != want || !errors.Is(err, ErrNoAccess) {
		t.Fatalf("by service: %+v %v", got, err)
	}
	got = Target{}
	if _, err := r.OpenLANPackets(context.Background(), "172.16.0.1", 53, nil); !errors.Is(err, ErrNotRouted) || got != (Target{}) {
		t.Fatalf("unrouted went to %+v: %v", got, err)
	}
}

func TestOpenLANNamesThePortAndHostWhenRefusedOrUnanswered(t *testing.T) {
	r := testRouter()
	r.dial = func(_ context.Context, target Target) (net.Conn, error) {
		if strings.HasSuffix(target.Address, ":5432") {
			return nil, errors.Join(ErrNoAccess, errors.New("server: 403"))
		}
		return nil, errors.Join(ErrNotAnswering, errors.New("remote: connection refused"))
	}
	_, err := r.OpenLAN(context.Background(), "NAS.home.example.test.", 5432)
	var refusal *Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, ErrNoAccess) || !strings.HasPrefix(refusal.Message, "You don't have access to port 5432 of nas.home.example.test.") {
		t.Fatalf("no access = %v", err)
	}
	_, err = r.OpenLAN(context.Background(), "192.168.3.4.home.example.test", 8080)
	if !errors.As(err, &refusal) || !errors.Is(err, ErrNotAnswering) || !strings.HasPrefix(refusal.Message, "Nothing is answering on port 8080 of 192.168.3.4.home.example.test (through home).") {
		t.Fatalf("not answering = %v", err)
	}
}

func TestLocalPrefixesReadsThisComputer(t *testing.T) {
	prefixes, ok := LocalPrefixes()
	if !ok {
		t.Fatal("interfaces unreadable")
	}
	for _, prefix := range prefixes {
		if prefix.Addr().IsLoopback() || prefix.Addr().IsLinkLocalUnicast() || prefix != prefix.Masked() {
			t.Fatalf("unexpected local prefix %v", prefix)
		}
	}
}

// A deny reads the same on every route: the name, the address on this computer, the subnet and the exit node.
func TestEveryRouteSaysAnAccessRuleBlocksIt(t *testing.T) {
	r := testRouter()
	r.SetExit(testExit{})
	r.dial = func(context.Context, Target) (net.Conn, error) {
		return nil, errors.Join(ErrBlocked, errors.New("denied"))
	}
	open := map[string]func() (net.Conn, error){
		"name":        func() (net.Conn, error) { return r.OpenLAN(t.Context(), "nas.home.example.test", 443) },
		"address":     func() (net.Conn, error) { return r.OpenService(t.Context(), "svc_nas", 443) },
		"subnet name": func() (net.Conn, error) { return r.OpenLAN(t.Context(), "192.168.1.5.home.example.test", 443) },
		"subnet's own": func() (net.Conn, error) {
			return r.OpenService(t.Context(), HostID("svc_lan", "127.100.128.9"), 443)
		},
		"exit node": func() (net.Conn, error) { return r.OpenLAN(t.Context(), "example.org", 443) },
	}
	for route, open := range open {
		var refusal *Refusal
		if _, err := open(); !errors.As(err, &refusal) || refusal.Err != ErrBlocked || !strings.HasPrefix(refusal.Message, "An access rule blocks port 443 of ") {
			t.Errorf("%s: %v", route, err)
		}
	}
}

// A due company sign-in reads the same on every route, the exit node included, and says what to do.
func TestEveryRouteSaysTheCompanySignInIsDue(t *testing.T) {
	r := testRouter()
	r.SetExit(testExit{})
	r.dial = func(context.Context, Target) (net.Conn, error) {
		return nil, errors.Join(ErrNoAccess, &api.APIError{Status: 403, Code: api.TeamSSORequiredCode, Details: map[string]any{"team_id": "acme"}})
	}
	for _, host := range []string{"nas.home.example.test", "192.168.1.5.home.example.test", "example.org"} {
		var refusal *Refusal
		if _, err := r.OpenLAN(t.Context(), host, 443); !errors.As(err, &refusal) || refusal.Err != ErrSignInDue || !strings.Contains(refusal.Message, "`pb switch acme`") || refusal.Title() != "Needs company sign-in" {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// An access rule on one service of a machine outside the account's list brings that service's machine by name, and no
// address or port of it; a name the account already has, or two such machines share, is not given to it.
func TestServiceMachinesAreOnlyTheServicesOfAMachineNotListed(t *testing.T) {
	item := func(id, alias string, services ...api.LANService) api.MachineServicesMachine {
		return api.MachineServicesMachine{MachineID: id, Alias: alias, ExpiresAt: time.Now().Add(time.Hour), LANServices: services,
			Services: []api.MachineServicePort{{Port: 8080}}}
	}
	nas := api.LANService{ID: "svc_nas", Kind: "host"}
	mine := []api.UserMachine{{ID: "mch_mine", Alias: "Home"}}
	expired := item("mch_old", "old", nas)
	expired.ExpiresAt = time.Now().Add(-time.Hour)
	found := ServiceMachines(mine, []api.MachineServicesMachine{item("mch_mine", "Home", nas), item("mch_team", "Lab", nas), item("mch_ports", "ports"),
		item("mch_home", "home", nas), item("mch_twin1", "twin", nas), item("mch_twin2", "twin", nas), item("mch_picked", "picked", nas), expired})
	var ids []string
	for _, m := range found {
		ids = append(ids, m.ID)
		if m.AssignedIP != "" || len(m.Permissions) != 0 || !m.Online {
			t.Errorf("%+v, want an online machine with no address and no permission", m)
		}
	}
	if got := strings.Join(ids, " "); got != "mch_team mch_home mch_twin1 mch_twin2 mch_picked" {
		t.Fatalf("service machines = %s", got)
	}
	other := nas
	nas.Workspace, other.Workspace, other.ID = "team-a", "personal", "svc_own"
	both := item("mch_a", "a", nas, other)
	both.PortNames = []api.PortName{{Name: "app", Port: 3000, Workspace: "team-a"}, {Name: "app", Port: 4000, Workspace: "personal"}}
	both.TopLevelNames = both.PortNames
	both.FrontDesks = []wire.WorkspaceFrontDesk{{Workspace: "team-a", FrontDesk: api.FrontDesk{Port: 443, Scheme: "https"}}, {Workspace: "personal", FrontDesk: api.FrontDesk{Port: 8080, Scheme: "http"}}}
	both.BlockedServices = []api.BlockedService{{Name: "cam", Workspace: "personal"}}
	for workspace, want := range map[string]struct{ service, app, desk, blocked int }{"team-a": {1, 3000, 443, 0}, "personal": {1, 4000, 8080, 1}, "team-b": {0, 0, 80, 0}} {
		got := InWorkspace([]api.MachineServicesMachine{both}, workspace)[0]
		app := 0
		for _, name := range slices.Concat(got.PortNames, got.TopLevelNames) {
			app += name.Port
		}
		if len(got.LANServices) != want.service || app != 2*want.app || got.FrontDesk().Port != want.desk || len(got.BlockedServices) != want.blocked {
			t.Errorf("in %s: %+v", workspace, got)
		}
	}
	owner := NameServiceMachines(map[string]string{"home": "mch_mine"}, map[string]bool{"picked": true}, found)
	if len(owner) != 2 || owner["home"] != "mch_mine" || owner["lab"] != "mch_team" {
		t.Errorf("names = %v, want home kept and lab added", owner)
	}
}

// A device the publishing machine has just found at another address is dialed there, once this computer has it.
func TestAMovedDeviceIsDialedAtItsNewAddress(t *testing.T) {
	services := func(ip string) []Service {
		return []Service{{ID: "svc_nas", MachineID: "machine_home", Machine: "home", Hosts: []string{"nas.home.example.test"}, Kind: "host", Target: ip},
			{ID: "svc_lan", MachineID: "machine_home", Kind: "subnet", Target: "192.168.1.0/24", LANIPs: map[string]string{"127.100.128.9": ip}}}
	}
	for name, id := range map[string]string{"a published device": "svc_nas", "a subnet's device": HostID("svc_lan", "127.100.128.9")} {
		var dialed []string
		var r *Router
		r = NewRouter(func(_ context.Context, target Target) (net.Conn, error) {
			dialed = append(dialed, target.Address)
			if target.Address == "192.168.1.5:22" {
				go r.SetServices(services("192.168.1.31"))
				return nil, ErrMoved
			}
			conn, peer := net.Pipe()
			_ = peer.Close()
			return conn, nil
		})
		r.SetServices(services("192.168.1.5"))
		conn, err := r.OpenService(t.Context(), id, 22)
		if err != nil || len(dialed) != 2 || dialed[1] != "192.168.1.31:22" {
			t.Fatalf("%s: dialed %v, %v", name, dialed, err)
		}
		_ = conn.Close()
	}
}

// A name leads to its host unless a machine has it, or it is another workspace's.
func TestNamesNeverTakeAMachinesName(t *testing.T) {
	host := func(machine, id, name, workspace string) api.LANService {
		return api.LANService{ID: id, Name: name, Kind: "host", Names: []string{name, name + "." + machine}, Target: "192.168.1.5", Workspace: workspace}
	}
	services := []api.MachineServicesMachine{
		{MachineID: "m_1", Alias: "Home", TopLevelNames: []api.PortName{{Name: "app", Port: 3000}, {Name: "box", Port: 3000}},
			LANServices: []api.LANService{host("home", "svc_nas", "nas", "team-a"), host("home", "svc_box", "box", "team-a"), host("home", "svc_home", "home", "team-a"),
				host("home", "svc_two", "two", "team-a"), host("home", "svc_gw", "gateway", "team-a"),
				{ID: "svc_long", Name: "long", Names: []string{"long.home"}, Kind: "host", Target: "192.168.1.6", Workspace: "team-a"},
				{ID: "svc_bad", Name: "bad", Names: []string{"bad.elsewhere.lab", "22", "8000.nas.home"}, Kind: "host", Target: "192.168.1.7", Workspace: "team-a"}}},
		{MachineID: "m_2", Alias: "lab", LANServices: []api.LANService{host("lab", "svc_nas2", "nas", "personal")}},
		{MachineID: "m_4", Alias: "twin", TopLevelNames: []api.PortName{{Name: "theirs", Port: 3000}}, LANServices: []api.LANService{host("twin", "svc_tv", "tv", "personal")}},
	}
	owner := map[string]string{"home": "m_1", "lab": "m_2", "box": "m_3"}
	shared := map[string]bool{"two": true, "twin": true}
	names := Names(InWorkspace(services, "team-a"), owner, shared)
	want := map[string][]string{"svc_nas": {"nas", "nas.home"}, "svc_box": {"box.home"}, "svc_home": {"home.home"}, "svc_two": {"two.home"}, "svc_gw": {"gateway.home"},
		"svc_long": {"long.home"}}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	if got := ShortNames(services, names, owner, shared); !slices.Equal(got, []string{"app", "nas"}) {
		t.Errorf("short names = %v", got)
	}
	if other := Names(InWorkspace(services, "team-b"), owner, shared); len(other) != 0 {
		t.Errorf("names = %v in a workspace that has none of them", other)
	}
	// In its own workspace the second machine's same-named service keeps its dotted name.
	if own := Names(InWorkspace(services, "personal"), owner, shared); !slices.Equal(own["svc_nas2"], []string{"nas", "nas.lab"}) {
		t.Errorf("personal names = %v, want svc_nas2 named nas and nas.lab", own)
	}
	services[0].LANServices = append(services[0].LANServices, api.LANService{ID: "svc_web", Name: "web", Kind: "host_port", Names: []string{"web", "web.nas", "web.nas.home"}, Target: "192.168.1.5", Port: 8000, Workspace: "team-a"})
	names = Names(InWorkspace(services, "team-a"), owner, shared)
	if !slices.Equal(names["svc_web"], []string{"web", "web.nas", "web.nas.home"}) {
		t.Errorf("an app on a device is named %q", names["svc_web"])
	}
	router := NewRouter(nil)
	router.SetServices(FromSnapshot(services, owner, names, "example.test"))
	if target, _, _, err := router.service("svc_web", 8000); err != nil || target.Address != "192.168.1.5:8000" || target.ServiceID != "svc_web" {
		t.Errorf("an app on a device: %+v %v", target, err)
	}
	if target, _, _, err := router.service("svc_web", 22); err == nil {
		t.Errorf("an app on a device opens another port: %+v", target)
	}
	if got := router.Short(); len(got) != 1 || got[0] != "nas" {
		t.Errorf("Short() = %v", got)
	}
	for name, id := range map[string]string{"nas.example.test": "svc_nas", "nas.home.example.test": "svc_nas", "long.home.example.test": "svc_long"} {
		if target, err := router.Resolve(name, 22); err != nil || target.ServiceID != id {
			t.Errorf("%s: %+v %v", name, target, err)
		}
	}
	for _, name := range []string{"box.example.test", "home.example.test", "nas.lab.example.test", "tv.example.test", "tv.twin.example.test", "long.example.test", "web.example.test", "web.nas.home.example.test"} {
		if target, err := router.Resolve(name, 22); err == nil {
			t.Errorf("%s leads to %+v", name, target)
		}
	}
}
