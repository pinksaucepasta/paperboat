package lanroute

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

type testExit struct{}

func (testExit) MachineID() string { return "machine_exit" }
func (testExit) Routes(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err != nil || !addr.IsPrivate()
}
func (testExit) PAC() string { return "  return proxy;\n" }

func testRouter(local ...string) *Router {
	r := NewRouter(nil)
	r.local = func() ([]netip.Prefix, bool) {
		var prefixes []netip.Prefix
		for _, text := range local {
			prefixes = append(prefixes, netip.MustParsePrefix(text))
		}
		return prefixes, true
	}
	r.SetServices([]Service{
		{ID: "svc_nas", MachineID: "machine_home", Host: "NAS.home.example.test.", Kind: "host", Target: "192.168.1.5"},
		{ID: "svc_new", MachineID: "machine_home", Host: "new.home.example.test", Kind: "host", Target: "printer.lan.example.test"},
		{ID: "svc_lan", MachineID: "machine_home", Host: "net.home.example.test", Kind: "subnet", Target: "192.168.0.0/16"},
		{ID: "svc_cams", MachineID: "machine_office", Host: "cams.office.example.test", Kind: "subnet", Target: "192.168.7.0/24"},
		{ID: "svc_v6", MachineID: "machine_home", Host: "v6.home.example.test", Kind: "subnet", Target: "fd00:1::/48"},
		{ID: "svc_office", MachineID: "machine_office", Host: "lan.office.example.test", Kind: "subnet", Target: "10.20.0.0/16"},
		// Left out: a range that is not canonical, loopback/link-local/everything ranges, an IPv4-mapped range, a
		// host with no target, a name a browser's PAC would refuse, a numeric name, no ID.
		{ID: "svc_loop", MachineID: "machine_home", Kind: "subnet", Target: "127.0.0.0/8"},
		{ID: "svc_ll", MachineID: "machine_home", Kind: "subnet", Target: "169.254.0.0/16"},
		{ID: "svc_all", MachineID: "machine_home", Kind: "subnet", Target: "0.0.0.0/0"},
		{ID: "svc_mapped", MachineID: "machine_home", Kind: "subnet", Target: "::ffff:192.168.9.0/120"},
		{ID: "svc_under", MachineID: "machine_home", Host: "my_db.home.example.test", Kind: "host", Target: "10.0.0.9"},
		{ID: "svc_num", MachineID: "machine_home", Host: "2130706433", Kind: "host", Target: "10.0.0.9"},
		{ID: "svc_bad1", MachineID: "machine_home", Kind: "subnet", Target: "10.1.2.3/16"},
		{ID: "svc_bad2", MachineID: "machine_home", Host: "bad.home.example.test", Kind: "host"},
		{MachineID: "machine_home", Host: "noid.home.example.test", Kind: "host", Target: "10.0.0.9"},
	})
	return r
}

func TestResolvePicksServiceNameThenMostSpecificSubnet(t *testing.T) {
	r := testRouter("10.20.3.0/24")
	cases := []struct {
		host string
		port uint16
		want Target
		err  error
	}{
		{"nas.home.example.test", 8080, Target{KindLANService, "machine_home", "svc_nas", "192.168.1.5:8080"}, nil},
		{"NAS.home.example.test.", 22, Target{KindLANService, "machine_home", "svc_nas", "192.168.1.5:22"}, nil},
		{"nas.home.example.test", 61000, Target{KindLANService, "machine_home", "svc_nas", "192.168.1.5:61000"}, nil}, // any port
		{"192.168.3.4", 443, Target{KindLANService, "machine_home", "svc_lan", "192.168.3.4:443"}, nil},
		{"192.168.7.9", 554, Target{KindLANService, "machine_office", "svc_cams", "192.168.7.9:554"}, nil},     // most specific
		{"192.168.7.9", 61000, Target{KindLANService, "machine_office", "svc_cams", "192.168.7.9:61000"}, nil}, // any port
		{"new.home.example.test", 80, Target{KindLANService, "machine_home", "svc_new", "printer.lan.example.test:80"}, nil},
		{"[fd00:1::5%eth0]", 22, Target{}, ErrNotRouted},
		{"127.0.0.1", 5432, Target{}, ErrNotRouted},
		{"169.254.169.254", 80, Target{}, ErrNotRouted},
		{"my_db.home.example.test", 22, Target{}, ErrNotRouted},
		{"2130706433", 22, Target{}, ErrNotRouted},
		{"010.0.0.1", 22, Target{}, ErrNotRouted},
		{"::ffff:192.168.3.4", 22, Target{KindLANService, "machine_home", "svc_lan", "192.168.3.4:22"}, nil},
		{"[fd00:1::5]", 22, Target{KindLANService, "machine_home", "svc_v6", "[fd00:1::5]:22"}, nil},
		{"10.20.9.9", 22, Target{}, ErrNotRouted}, // overlaps this computer's own network
		{"172.16.0.1", 22, Target{}, ErrNotRouted},
		{"other.home.example.test", 22, Target{}, ErrNotRouted},
		{"bad.home.example.test", 22, Target{}, ErrNotRouted},
		{"10.1.2.3", 22, Target{}, ErrNotRouted},
		{"nas.home.example.test", 0, Target{}, ErrNotRouted},
		{"nas home", 22, Target{}, ErrNotRouted},
	}
	for _, c := range cases {
		got, err := r.Resolve(c.host, c.port)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Resolve(%q, %d) = %+v, %v; want %+v, %v", c.host, c.port, got, err, c.want, c.err)
		}
	}
}

func TestResolveFallsThroughToExitOnlyWhereTheRuleSays(t *testing.T) {
	r := testRouter()
	if _, err := r.Resolve("example.org", 443); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("no exit node: %v", err)
	}
	r.SetExit(testExit{})
	got, err := r.Resolve("Example.org", 443)
	if err != nil || got != (Target{Kind: KindExit, MachineID: "machine_exit", Address: "example.org:443"}) {
		t.Fatalf("exit = %+v, %v", got, err)
	}
	if _, err := r.Resolve("172.16.0.1", 80); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("the exit rule refuses private addresses: %v", err)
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

func TestLANRoutesSkipsRangesOverlappingThisComputer(t *testing.T) {
	r := testRouter("192.168.7.0/25")
	r.SetExit(testExit{})
	routes, _ := r.LANRoutes(context.Background())
	want := Routes{Hosts: []string{"nas.home.example.test", "new.home.example.test"}, Subnets: []string{"fd00:1::/48", "10.20.0.0/16"}, Skipped: []string{"192.168.7.0/24", "192.168.0.0/16"}, Exit: "  return proxy;\n"}
	if !reflect.DeepEqual(routes, want) {
		t.Fatalf("routes = %+v\nwant %+v", routes, want)
	}
	// The network goes away: the ranges come back at the next read.
	r.local = func() ([]netip.Prefix, bool) { return nil, true }
	routes, _ = r.LANRoutes(context.Background())
	if len(routes.Subnets) != 4 || len(routes.Skipped) != 0 {
		t.Fatalf("subnets = %v skipped = %v", routes.Subnets, routes.Skipped)
	}
	// This computer's networks cannot be read: no range is routed (fail closed).
	r.local = func() ([]netip.Prefix, bool) { return nil, false }
	routes, _ = r.LANRoutes(context.Background())
	if len(routes.Subnets) != 0 || len(routes.Skipped) != 4 {
		t.Fatalf("unknown networks: subnets = %v skipped = %v", routes.Subnets, routes.Skipped)
	}
	if _, err := r.Resolve("10.20.1.1", 22); !errors.Is(err, ErrNotRouted) {
		t.Fatalf("unknown networks routed: %v", err)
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
	conn, err := r.OpenLAN(context.Background(), "192.168.3.4", 80)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if got != (Target{KindLANService, "machine_home", "svc_lan", "192.168.3.4:80"}) {
		t.Fatalf("target = %+v", got)
	}
	got = Target{}
	if _, err := r.OpenLAN(context.Background(), "172.16.0.1", 80); !errors.Is(err, ErrNotRouted) || got != (Target{}) {
		t.Fatalf("unrouted dialed %+v: %v", got, err)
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
	if !errors.As(err, &refusal) || !errors.Is(err, ErrNoAccess) || refusal.Message != "No access to port 5432 of nas.home.example.test: an access rule must allow it." {
		t.Fatalf("no access = %v", err)
	}
	_, err = r.OpenLAN(context.Background(), "192.168.3.4", 8080)
	if !errors.As(err, &refusal) || !errors.Is(err, ErrNotAnswering) || refusal.Message != "Nothing is answering on port 8080 of 192.168.3.4." {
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
