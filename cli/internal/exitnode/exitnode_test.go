package exitnode

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExcludedKeepsLocalTrafficOffTheExit(t *testing.T) {
	interfaces := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:1::/64")}
	excluded := []string{
		// every fixed range
		"0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.127.255.254", "127.0.0.1", "127.100.0.1",
		"169.254.169.254", "172.16.0.1", "172.31.255.255", "192.168.1.1", "224.0.0.251", "239.1.1.1", "255.255.255.255",
		"::", "::1", "[::1]", "fc00::1", "fd12:3456::1", "fe80::1", "fe80::1%eth0", "febf::1", "ff02::fb",
		"::ffff:10.0.0.1", "::ffff:192.168.0.1", "::ffff:8.8.8.8", "::a00:1", "64:ff9b::a00:1", "2002:a00:1::1",
		"240.0.0.1", "192.0.0.170",
		// IPv4 spellings inet_aton accepts and netip refuses
		"127.1", "0x7f.0.0.1", "0177.0.0.1", "10.1", "example.0x1",
		// the user's own interface subnets, even public ones
		"203.0.113.7", "2001:db8:1::42", "[2001:db8:1::42]",
		// local-only names and Paperboat's own names
		"localhost", "app.localhost", "printer.local", "nas.lan", "router.home.arpa", "db.internal", "intranet", "intranet.", "LOCALHOST.", "localhost..", "printer.local.",
		"example.test", "homelab.example.test", "app.homelab.example.test", "App.HomeLab.Example.Test.",
		"",
	}
	for _, host := range excluded {
		if !Excluded(host, interfaces, "Example.Test.") {
			t.Errorf("%q went through the exit node", host)
		}
	}
	routed := []string{
		"1.1.1.1", "8.8.8.8", "100.63.255.255", "100.128.0.0", "172.15.255.255", "172.32.0.0", "192.169.0.1",
		"169.255.0.1", "203.0.114.1", "2606:4700::1111", "[2606:4700::1111]", "[2606:4700::1111].", "2001:db8:2::1",
		"www.example.com.", "a1.example.com",
		"example.com", "www.example.com", "notexample.test", "example.test.evil.com", "local.example.com", "lan.io",
	}
	for _, host := range routed {
		if Excluded(host, interfaces, "example.test") {
			t.Errorf("%q stayed off the exit node", host)
		}
	}
	if Excluded("anything.example", nil, "") {
		t.Error("an empty domain excluded a public name")
	}
}

func TestInterfacePrefixesMasksDropsLoopbackAndBounds(t *testing.T) {
	addresses := []net.Addr{
		&net.IPNet{IP: net.ParseIP("192.168.1.23"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("192.168.1.24").To16(), Mask: net.CIDRMask(120, 128)},
		&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)},
		&net.IPNet{IP: net.ParseIP("2001:db8::5"), Mask: net.CIDRMask(64, 128)},
		&net.IPAddr{IP: net.ParseIP("8.8.8.8")},
	}
	got := interfacePrefixes(addresses)
	want := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2001:db8::/64")}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("interface prefixes = %v, want %v", got, want)
	}
	var many []net.Addr
	for i := 0; i < 200; i++ {
		many = append(many, &net.IPNet{IP: net.IPv4(198, 18, byte(i), 1), Mask: net.CIDRMask(24, 32)})
	}
	if len(interfacePrefixes(many)) != maximumInterfacePrefixes {
		t.Fatal("interface prefixes are not bounded")
	}
}

func TestPACRulesProxyEverythingElseWithoutDirectFallback(t *testing.T) {
	rules := PACRules("PROXY 127.0.0.1:4567", []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:1::/64")}, "Example.Test")
	for _, want := range []string{
		`isInNet(exitHost, "10.0.0.0", "255.0.0.0")`,
		`isInNet(exitHost, "100.64.0.0", "255.192.0.0")`,
		`isInNet(exitHost, "172.16.0.0", "255.240.0.0")`,
		`isInNet(exitHost, "192.168.0.0", "255.255.0.0")`,
		`isInNet(exitHost, "169.254.0.0", "255.255.0.0")`,
		`isInNet(exitHost, "127.0.0.0", "255.0.0.0")`,
		`isInNet(exitHost, "203.0.113.0", "255.255.255.0")`,
		`isInNetEx(exitHost, "2001:db8:1::/64")`,
		`/^f[cd][0-9a-f]{2}:/`, `/^fe[89ab][0-9a-f]:/`,
		`isPlainHostName(exitHost)`,
		`exitHost === "example.test" || dnsDomainIs(exitHost, ".example.test")`,
		`dnsDomainIs(exitHost, ".local")`,
		`host.toLowerCase().replace(/\.+$/, '')`,
		`/(^|\.)(0x[0-9a-f]*|[0-9]+)$/.test(exitHost)`,
		`/^(::|[0-9a-f]{1,2}:|0[0-9a-f]{2}:|00[0-9a-f]{2}:)/.test(exitHost)`,
		`/^2002:/.test(exitHost)`,
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("PAC rules miss %s:\n%s", want, rules)
		}
	}
	if !strings.HasSuffix(rules, "  return \"PROXY 127.0.0.1:4567\";\n") || strings.Contains(rules, "PROXY 127.0.0.1:4567; DIRECT") {
		t.Fatalf("PAC rules do not end in the exit proxy alone:\n%s", rules)
	}
	// isInNet resolves names: it must only ever see an IPv4 literal.
	ipv4Branch := rules[strings.Index(rules, "if (/^(25[0-5]"):strings.Index(rules, "} else if")]
	if strings.Count(rules, "isInNet(") != strings.Count(ipv4Branch, "isInNet(") {
		t.Fatal("isInNet runs outside the IPv4 literal branch")
	}
	if strings.Contains(rules, "dnsResolve") || strings.Contains(rules, "myIpAddress") {
		t.Fatal("PAC rules resolve names")
	}
}

func TestSelectionPersistsPerStateFolder(t *testing.T) {
	path := Path(t.TempDir())
	if _, ok, err := Load(path); ok || err != nil {
		t.Fatalf("missing selection: ok=%v err=%v", ok, err)
	}
	want := Selection{MachineID: "mch_01HXYZ", Alias: "team/exit-box", SelectedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || (info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Fatalf("selection file is readable by others: %v %v", info, err)
	}
	got, ok, err := Load(path)
	if err != nil || !ok || got != want {
		t.Fatalf("Load = %+v %v %v, want %+v", got, ok, err, want)
	}
	if ok, err := Clear(path); !ok || err != nil {
		t.Fatalf("Clear = %v %v", ok, err)
	}
	if ok, err := Clear(path); ok || err != nil {
		t.Fatalf("second Clear = %v %v", ok, err)
	}
	if _, ok, _ := Load(path); ok {
		t.Fatal("cleared selection still loads")
	}
}

func TestSelectionRefusesWhatPbNeverWrites(t *testing.T) {
	now := time.Now()
	for _, bad := range []Selection{
		{Alias: "box", SelectedAt: now},
		{MachineID: "mch_1", SelectedAt: now},
		{MachineID: "mch_1", Alias: "box"},
		{MachineID: "../mch", Alias: "box", SelectedAt: now},
		{MachineID: strings.Repeat("a", 129), Alias: "box", SelectedAt: now},
		{MachineID: "mch_1", Alias: "box\x1b[2J", SelectedAt: now},
	} {
		if err := Save(filepath.Join(t.TempDir(), fileName), bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("Save(%+v) = %v", bad, err)
		}
	}
	for _, body := range []string{
		`{"machine_id":"mch_1","alias":"box"}`,
		`{"machine_id":"mch_1","alias":"box","selected_at":"2026-12-15T10:00:00Z","extra":1}`,
		`{"machine_id":"mch_1","alias":"box","selected_at":"2026-12-15T10:00:00Z"} {}`,
		`{"machine_id":"mch 1","alias":"box","selected_at":"2026-12-15T10:00:00Z"}`,
		`{"machine_id":"mch_1","alias":"` + strings.Repeat("a", maximumFileBytes) + `","selected_at":"2026-12-15T10:00:00Z"}`,
		`not json`,
	} {
		path := filepath.Join(t.TempDir(), fileName)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := Load(path); ok || !errors.Is(err, ErrInvalid) {
			t.Errorf("Load(%.60s) = ok %v err %v", body, ok, err)
		}
	}
}

func TestEvaluateNeverClaimsTheExitWhenItCarriesNothing(t *testing.T) {
	selection := Selection{MachineID: "mch_1", Alias: "exit-box", SelectedAt: time.Now()}
	cases := []struct {
		selected, allowed, online bool
		want                      State
	}{
		{false, true, true, Off},
		{true, false, true, NotAllowed},
		{true, false, false, NotAllowed},
		{true, true, false, Offline},
		{true, true, true, Active},
	}
	for _, c := range cases {
		got := Evaluate(selection, c.selected, c.allowed, c.online)
		if got.State != c.want {
			t.Errorf("Evaluate(%v,%v,%v) = %s, want %s", c.selected, c.allowed, c.online, got.State, c.want)
		}
		claims := strings.Contains(got.Line, "go through exit-box")
		if claims != (c.want == Active) {
			t.Errorf("state %s line %q", got.State, got.Line)
		}
	}
	if line := Evaluate(selection, true, true, true).Line; line != "Browsers and proxy-aware apps go through exit-box. Other apps use your network. Not a kill switch." {
		t.Fatalf("scope line = %q", line)
	}
	for _, state := range []State{NotAllowed, Offline} {
		line := Evaluate(selection, true, state == Offline, false).Line
		if !strings.Contains(line, "all apps use your network") || !strings.Contains(line, "pb exit off") {
			t.Errorf("%s line does not say traffic is direct: %q", state, line)
		}
	}
	if line := Evaluate(selection, true, false, true).Line; !strings.Contains(line, "exit_node") {
		t.Errorf("refusal does not name the policy action: %q", line)
	}
}
