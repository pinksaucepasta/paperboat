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
		"010.1.2.3":       false, // inet_aton spellings Go does not read never go to OpenSSH
		"0xa.1.2.3":       false,
		"167838211":       false,
		"10.66051":        false,
		"10.1.2.3.":       false,
		"123abc.de":       true,
		"1e100.net":       true,
		"1$(id)":          true,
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

func TestNumericIPv4SpellingFollowsInetAton(t *testing.T) {
	for host, want := range map[string]bool{"10.1.2.3": true, "010.1.2.3": true, "0x0A.1.2.3": true, "0x": true, "10.66051": true, "167838211": true, "1.2.3.4.": true,
		"1.2.3.4.5": false, "1..2": false, "": false, "0xg.1.2.3": false, "1e100.net": false, "web": false, "fd00::1": false} {
		if got := NumericIPv4Spelling(host); got != want {
			t.Errorf("NumericIPv4Spelling(%q) = %v, want %v", host, got, want)
		}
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
		`Match host "0*,1*,2*,3*,4*,5*,6*,7*,8*,9*,*:*,!*'*" !exec "'/usr/local/bin/pb'` + lanDirectCheck() + `10.1.0.0/22,192.168.1.0/24,192.168.1.128/25,fd00:1:2::/48"` + "\n" + proxy +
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
	for _, edit := range []string{"9*,", "!*'*", "10.1.0.0/22,"} {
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
	if err != nil || !strings.Contains(string(rendered), `!exec "C:/PROGRA~1/PAPERB~1/pb.exe`+lanDirectCheck()+`10.1.0.0/22,`) {
		t.Fatalf("%v\n%s", err, rendered)
	}
	if _, ok := parseOwnedOpenSSH(rendered, "machines.example.test"); !ok {
		t.Fatal("the Windows fragment must parse back")
	}
}
