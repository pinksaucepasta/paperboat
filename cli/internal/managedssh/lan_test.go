package managedssh

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestParseServiceHostTakesExactlyServiceAndMachineLabels(t *testing.T) {
	service, machine, err := ParseServiceHost(" Web.Box.machines.example.test ", "machines.example.test")
	if err != nil || service != "web" || machine != "box" {
		t.Fatalf("got %q %q %v", service, machine, err)
	}
	for _, host := range []string{
		"box.machines.example.test",          // a machine, not a service
		"a.web.box.machines.example.test",    // three labels
		"22.box.machines.example.test",       // a numeric label is a raw port
		"-web.box.machines.example.test",     // not a label
		"web_x.box.machines.example.test",    // not a label
		"web..machines.example.test",         // empty machine label
		"web.box.other.example.test",         // another domain
		"web.box.machines.example.test.evil", // suffix only
		"192.168.1.5",
		"",
	} {
		if _, _, err := ParseServiceHost(host, "machines.example.test"); !errors.Is(err, ErrServiceHostInvalid) {
			t.Errorf("%q: got %v, want ErrServiceHostInvalid", host, err)
		}
	}
}

func TestLANPortPublishedReadsTheCanonicalPortSet(t *testing.T) {
	for _, c := range []struct {
		ports string
		port  uint16
		want  bool
	}{
		{"all", 22, true}, {"all", 0, false}, {"22", 22, true}, {"22", 2222, false},
		{"22,80,8000-8100", 80, true}, {"22,80,8000-8100", 8050, true}, {"22,80,8000-8100", 8101, false},
		{"", 22, false}, {"x", 22, false}, {"0-30", 22, false}, {"30-20", 22, false}, {"22-", 22, false},
	} {
		if got := LANPortPublished(c.ports, c.port); got != c.want {
			t.Errorf("LANPortPublished(%q, %d) = %v, want %v", c.ports, c.port, got, c.want)
		}
	}
}

func lanRoute(machine, prefix string) LANSubnetRoute {
	return LANSubnetRoute{MachineID: "machine_" + machine, MachineAlias: machine, ServiceID: "service_" + machine + prefix, ServiceName: "net", Prefix: netip.MustParsePrefix(prefix), Ports: "22"}
}

func TestMatchLANSubnetNeedsExactlyOneMachine(t *testing.T) {
	address := netip.MustParseAddr("192.168.1.5")
	routes := []LANSubnetRoute{lanRoute("home", "192.168.0.0/16"), lanRoute("home", "192.168.1.0/24"), lanRoute("office", "10.0.0.0/16")}
	route, err := MatchLANSubnet(address, routes, nil, "")
	if err != nil || route.MachineID != "machine_home" || route.Prefix.String() != "192.168.1.0/24" {
		t.Fatalf("one machine, most specific prefix: got %+v %v", route, err)
	}
	if route, err := MatchLANSubnet(netip.MustParseAddr("::ffff:192.168.1.5"), routes, nil, ""); err != nil || route.MachineID != "machine_home" {
		t.Fatalf("an IPv4-mapped address is the IPv4 address: %+v %v", route, err)
	}
	several := append(routes, lanRoute("cabin", "192.168.1.0/24"))
	_, err = MatchLANSubnet(address, several, nil, "")
	var ambiguous *LANSubnetAmbiguousError
	if !errors.As(err, &ambiguous) || strings.Join(ambiguous.Machines, ",") != "cabin,home" || !strings.Contains(err.Error(), "pb ssh --via <machine> user@192.168.1.5") {
		t.Fatalf("several machines: got %v", err)
	}
	if route, err := MatchLANSubnet(address, several, nil, "CABIN"); err != nil || route.MachineID != "machine_cabin" {
		t.Fatalf("--via by name: %+v %v", route, err)
	}
	if route, err := MatchLANSubnet(address, several, nil, "machine_home"); err != nil || route.MachineID != "machine_home" {
		t.Fatalf("--via by ID: %+v %v", route, err)
	}
	if _, err := MatchLANSubnet(address, several, nil, "office"); !errors.Is(err, ErrLANAddressUnpublished) || !strings.Contains(err.Error(), "office publishes no service") {
		t.Fatalf("--via a machine without it: %v", err)
	}
	if _, err := MatchLANSubnet(netip.MustParseAddr("172.16.0.1"), several, nil, ""); !errors.Is(err, ErrLANAddressUnpublished) {
		t.Fatalf("no subnet: %v", err)
	}
	if _, err := MatchLANSubnet(netip.MustParseAddr("fe80::1%eth0"), several, nil, ""); !errors.Is(err, ErrLANAddressUnpublished) {
		t.Fatalf("a zoned address is never routed: %v", err)
	}
	v6 := []LANSubnetRoute{lanRoute("home", "fd00:1:2::/48")}
	if route, err := MatchLANSubnet(netip.MustParseAddr("fd00:1:2::9"), v6, nil, ""); err != nil || route.MachineID != "machine_home" {
		t.Fatalf("IPv6: %+v %v", route, err)
	}
}

func TestMatchLANSubnetNeverTakesOverThisComputersOwnNetworks(t *testing.T) {
	routes := []LANSubnetRoute{lanRoute("home", "192.168.1.0/24"), lanRoute("office", "10.0.0.0/16")}
	var local *LANAddressLocalError
	// The address is on a network this computer is on.
	if _, err := MatchLANSubnet(netip.MustParseAddr("192.168.1.5"), routes, []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}, ""); !errors.As(err, &local) || local.Local.String() != "192.168.1.0/24" {
		t.Fatalf("own network: %v", err)
	}
	// The address is not, but its published range overlaps one (contract: never route an overlapping range).
	if _, err := MatchLANSubnet(netip.MustParseAddr("10.0.9.9"), routes, []netip.Prefix{netip.MustParsePrefix("10.0.5.0/24")}, ""); !errors.As(err, &local) {
		t.Fatalf("overlapping range: %v", err)
	}
	// An unrelated local network changes nothing.
	if route, err := MatchLANSubnet(netip.MustParseAddr("10.0.9.9"), routes, []netip.Prefix{netip.MustParsePrefix("172.20.0.0/16")}, ""); err != nil || route.MachineID != "machine_office" {
		t.Fatalf("unrelated local network: %+v %v", route, err)
	}
}

func TestLANConnectsDirectlyOnlyLeavesPublishedRemoteAddressesToTheProxy(t *testing.T) {
	prefixes := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/22"), netip.MustParsePrefix("fd00:1:2::/48")}
	local := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	for host, want := range map[string]bool{
		"10.1.2.3":        false, // published, not local: the proxy takes it
		"fd00:1:2::5":     false,
		"10.1.4.1":        true, // a superset pattern hit outside the prefix: OpenSSH connects itself
		"192.168.1.5":     true,
		"web.lan":         true,
		"fe80::1%en0":     true,
		"::ffff:10.1.0.1": false,
	} {
		if got := LANConnectsDirectly(host, prefixes, local); got != want {
			t.Errorf("LANConnectsDirectly(%q) = %v, want %v", host, got, want)
		}
	}
	if !LANConnectsDirectly("10.1.2.3", prefixes, []netip.Prefix{netip.MustParsePrefix("10.1.1.0/24")}) {
		t.Error("a published range that overlaps a local network must be left to OpenSSH")
	}
}

func TestParseLANPrefixesKeepsTheContractBounds(t *testing.T) {
	prefixes, err := ParseLANPrefixes("10.1.0.0/16,192.168.1.7/32,fd00:1:2::/48")
	if err != nil || len(prefixes) != 3 {
		t.Fatalf("got %v %v", prefixes, err)
	}
	for _, value := range []string{"", "10.0.0.0/8", "10.1.0.1/16", "fd00::/32", "::ffff:10.1.0.0/112", "x", "10.1.0.0/16,", "10.1.0.0/16 --x"} {
		if _, err := ParseLANPrefixes(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}

func lanFragment() ownedOpenSSH {
	return ownedOpenSSH{
		Agent: "/run/pb/agent.sock", Identity: "/home/u/.ssh/pb.pub", ProxyCommand: `"/usr/local/bin/pb" __ssh-proxy --host %h --port %p --user "%r"`, KnownHostsCommand: "/bin/cat /run/pb/known", CertificateCommand: "'/usr/local/bin/pb'",
		Targets:     []OpenSSHAliasTarget{{Alias: "box", User: "deploy", Port: 22}},
		LANPrefixes: SortLANPrefixes([]netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("10.1.0.0/22"), netip.MustParsePrefix("fd00:1:2::/48"), netip.MustParsePrefix("192.168.1.128/25"), netip.MustParsePrefix("10.1.0.0/22")}),
	}
}

func TestOwnedOpenSSHRoutesServicesAndPublishedSubnetsToTheProxy(t *testing.T) {
	rendered, err := formatOwnedOpenSSH("machines.example.test", lanFragment())
	if err != nil {
		t.Fatal(err)
	}
	proxy := `    ProxyCommand "/usr/local/bin/pb" __ssh-proxy --host %h --port %p --user "%r"` + "\n"
	want := "Host *.*.machines.example.test\n" + proxy +
		`Match host "10.1.*,192.168.1.*,*:*" !exec "'/usr/local/bin/pb' __ssh-proxy --host %h --direct-check 10.1.0.0/22,192.168.1.0/24,192.168.1.128/25,fd00:1:2::/48"` + "\n" + proxy +
		"Host *.machines.example.test !*.*.machines.example.test\n" + proxy +
		"    KnownHostsCommand /bin/cat /run/pb/known\n"
	if !strings.Contains(string(rendered), want) {
		t.Fatalf("fragment lacks the LAN blocks:\n%s", rendered)
	}
	parsed, ok := parseOwnedOpenSSH(rendered, "machines.example.test")
	if !ok || len(parsed.LANPrefixes) != 4 || len(parsed.Targets) != 1 {
		t.Fatalf("the fragment must parse back: ok=%v %+v", ok, parsed)
	}
	// Without machines the Match exec still names pb, and still round-trips.
	owned := lanFragment()
	owned.Targets = nil
	rendered, err = formatOwnedOpenSSH("machines.example.test", owned)
	if parsed, ok := parseOwnedOpenSSH(rendered, "machines.example.test"); err != nil || !ok || parsed.CertificateCommand != "'/usr/local/bin/pb'" || len(parsed.LANPrefixes) != 4 {
		t.Fatalf("no machines: %v ok=%v %+v\n%s", err, ok, parsed, rendered)
	}
	// Without subnets there is no Match line, and an edited Match line is not ours.
	owned = lanFragment()
	owned.LANPrefixes = nil
	rendered, err = formatOwnedOpenSSH("machines.example.test", owned)
	if err != nil || strings.Contains(string(rendered), "direct-check") {
		t.Fatalf("no subnets: %v\n%s", err, rendered)
	}
	if _, ok := parseOwnedOpenSSH(rendered, "machines.example.test"); !ok {
		t.Fatal("a fragment without subnets must parse")
	}
	full, _ := formatOwnedOpenSSH("machines.example.test", lanFragment())
	for _, edit := range []string{"10.1.*,", "10.1.0.0/22,"} {
		if _, ok := parseOwnedOpenSSH([]byte(strings.Replace(string(full), edit, "", 1)), "machines.example.test"); ok {
			t.Errorf("a Match line without %q must not parse as ours", edit)
		}
	}
}

func TestOwnedOpenSSHRefusesASubnetListItCannotRender(t *testing.T) {
	for name, prefixes := range map[string][]netip.Prefix{
		"unsorted":   {netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("10.1.0.0/16")},
		"repeated":   {netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("10.1.0.0/16")},
		"too wide":   {netip.MustParsePrefix("10.0.0.0/8")},
		"not masked": {netip.MustParsePrefix("10.1.2.3/16")},
	} {
		owned := lanFragment()
		owned.LANPrefixes = prefixes
		if _, err := formatOwnedOpenSSH("machines.example.test", owned); !errors.Is(err, ErrOpenSSHConfigConflict) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	owned := lanFragment()
	owned.LANPrefixes = nil
	for third := range maxLANPrefixes + 1 {
		owned.LANPrefixes = append(owned.LANPrefixes, netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 1, byte(third), 0}), 24))
	}
	if _, err := formatOwnedOpenSSH("machines.example.test", owned); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Errorf("more than %d subnets: got %v", maxLANPrefixes, err)
	}
	owned.LANPrefixes = owned.LANPrefixes[:maxLANPrefixes]
	owned.CertificateCommand = `pb "x"`
	if _, err := formatOwnedOpenSSH("machines.example.test", owned); !errors.Is(err, ErrOpenSSHConfigConflict) {
		t.Errorf("a quoted exec command: got %v", err)
	}
}

// Windows writes the Match exec command as pb's 8.3 short path without quotes (managed_ssh_windows.go); the LAN line
// carries it the same way.
func TestOwnedOpenSSHLANMatchCarriesTheWindowsExecCommand(t *testing.T) {
	owned := lanFragment()
	owned.CertificateCommand = "C:/PROGRA~1/PAPERB~1/pb.exe"
	owned.ProxyCommand = `"//?/C:/Program Files/Paperboat/pb.exe" __ssh-proxy --host %h --port %p --user "%r"`
	rendered, err := formatOwnedOpenSSH("machines.example.test", owned)
	if err != nil || !strings.Contains(string(rendered), `!exec "C:/PROGRA~1/PAPERB~1/pb.exe __ssh-proxy --host %h --direct-check 10.1.0.0/22,`) {
		t.Fatalf("%v\n%s", err, rendered)
	}
	if _, ok := parseOwnedOpenSSH(rendered, "machines.example.test"); !ok {
		t.Fatal("the Windows fragment must parse back")
	}
}
