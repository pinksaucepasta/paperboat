package lanscan

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"golang.org/x/net/dns/dnsmessage"
)

func TestParseProcARP(t *testing.T) {
	fixture := `IP address       HW type     Flags       HW address            Mask     Device
192.168.1.1      0x1         0x2         aa:bb:cc:dd:ee:01     *        eth0
192.168.1.7      0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.1.9      0x1         0x6         aa:bb:cc:dd:ee:09     *        eth0
192.168.1.12     0x1         0x2         00:00:00:00:00:00     *        eth0
224.0.0.251      0x1         0x2         01:00:5e:00:00:fb     *        eth0
garbage
`
	rows := parseProcARP(strings.NewReader(fixture))
	if len(rows) != 2 || rows[0].ip.String() != "192.168.1.1" || rows[0].mac.String() != "aa:bb:cc:dd:ee:01" || rows[1].ip.String() != "192.168.1.9" {
		t.Fatalf("rows = %v", rows)
	}
}

func ipnetRow(family uint16, ip netip.Addr, mac []byte, state uint32) []byte {
	row := make([]byte, ipnetRowSize)
	binary.LittleEndian.PutUint16(row, family)
	if family == afInet {
		raw := ip.As4()
		copy(row[4:8], raw[:])
	} else {
		raw := ip.As16()
		copy(row[8:24], raw[:])
	}
	copy(row[40:], mac)
	binary.LittleEndian.PutUint32(row[72:], uint32(len(mac)))
	binary.LittleEndian.PutUint32(row[76:], state)
	return row
}

func TestParseIPNetTable2(t *testing.T) {
	mac := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}
	rows := [][]byte{
		ipnetRow(afInet, netip.MustParseAddr("192.168.1.1"), mac, 5),                      // reachable
		ipnetRow(afInet6, netip.MustParseAddr("fd12::5"), mac, 4),                         // stale
		ipnetRow(afInet, netip.MustParseAddr("192.168.1.2"), mac, 1),                      // incomplete
		ipnetRow(afInet, netip.MustParseAddr("192.168.1.3"), []byte{0, 0, 0, 0, 0, 0}, 6), // permanent, no MAC
		ipnetRow(afInet, netip.MustParseAddr("192.168.1.4"), mac[:4], 5),                  // wrong length
	}
	table := make([]byte, ipnetRowsOffset)
	binary.LittleEndian.PutUint32(table, uint32(len(rows)+3)) // claims more rows than the buffer holds
	for _, row := range rows {
		table = append(table, row...)
	}
	got := parseIPNetTable2(table)
	if len(got) != 2 || got[0].ip.String() != "192.168.1.1" || got[1].ip.String() != "fd12::5" || !bytes.Equal(got[1].mac, mac) {
		t.Fatalf("rows = %v", got)
	}
	if parseIPNetTable2(table[:4]) != nil {
		t.Fatal("short table parsed")
	}
}

func mdnsResponse(t *testing.T, records func(*dnsmessage.Builder)) []byte {
	t.Helper()
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true, Authoritative: true})
	if err := builder.StartAnswers(); err != nil {
		t.Fatal(err)
	}
	records(&builder)
	packet, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

func TestMDNSAnswersJoinServicesAndNames(t *testing.T) {
	name := dnsmessage.MustNewName
	header := func(n string, kind dnsmessage.Type) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: name(n), Type: kind, Class: dnsmessage.ClassINET, TTL: 120}
	}
	nas := mdnsResponse(t, func(b *dnsmessage.Builder) {
		_ = b.PTRResource(header("_ssh._tcp.local.", dnsmessage.TypePTR), dnsmessage.PTRResource{PTR: name("My NAS._ssh._tcp.local.")})
		_ = b.SRVResource(header("My NAS._ssh._tcp.local.", dnsmessage.TypeSRV), dnsmessage.SRVResource{Target: name("nas.local."), Port: 22})
		_ = b.AResource(header("nas.local.", dnsmessage.TypeA), dnsmessage.AResource{A: [4]byte{192, 168, 1, 20}})
		// Records after a TXT in the additional section are still read.
		_ = b.StartAdditionals()
		_ = b.TXTResource(header("My NAS._ssh._tcp.local.", dnsmessage.TypeTXT), dnsmessage.TXTResource{TXT: []string{"model=x"}})
		_ = b.SRVResource(header("My NAS._smb._tcp.local.", dnsmessage.TypeSRV), dnsmessage.SRVResource{Target: name("nas.local."), Port: 445})
	})
	// A responder that sends its SRV without an address record: the service lands on the responder's address.
	printer := mdnsResponse(t, func(b *dnsmessage.Builder) {
		_ = b.SRVResource(header("Office._ipp._tcp.local.", dnsmessage.TypeSRV), dnsmessage.SRVResource{Target: name("printer.local."), Port: 631})
	})
	answers := newMDNSAnswers()
	answers.add(netip.MustParseAddr("192.168.1.20"), nas)
	answers.add(netip.MustParseAddr("192.168.1.30"), printer)
	answers.add(netip.MustParseAddr("192.168.1.40"), []byte{1, 2, 3}) // malformed: ignored
	hints := answers.hints()
	got := hints[netip.MustParseAddr("192.168.1.20")]
	if got == nil || !slices.Equal(ranked(got.names), []string{"My NAS", "nas"}) || !slices.Equal(ranked(got.models), []string{"x"}) || len(got.services) != 2 ||
		!slices.Contains(got.services, wire.MDNSService{Type: "_ssh._tcp", Port: 22}) || !slices.Contains(got.services, wire.MDNSService{Type: "_smb._tcp", Port: 445}) {
		t.Fatalf("nas hint = %+v", got)
	}
	if p := hints[netip.MustParseAddr("192.168.1.30")]; p == nil || !slices.Equal(ranked(p.names), []string{"Office", "printer"}) || p.kind != wire.KindPrinter || !slices.Equal(p.services, []wire.MDNSService{{Type: "_ipp._tcp", Port: 631}}) {
		t.Fatalf("printer hint = %+v", p)
	}
	if len(hints) != 2 {
		t.Fatalf("hints = %v", hints)
	}
}

func TestMDNSQueryAsksEveryTypeWithUnicastResponse(t *testing.T) {
	for _, types := range [][]string{mdnsTypes, mdnsNameTypes} {
		packet, err := mdnsQuery(types)
		if err != nil || len(packet) > 512 {
			t.Fatalf("%d bytes, %v", len(packet), err)
		}
		var parser dnsmessage.Parser
		if _, err := parser.Start(packet); err != nil {
			t.Fatal(err)
		}
		questions, err := parser.AllQuestions()
		if err != nil || len(questions) != len(types) || questions[0].Type != dnsmessage.TypePTR || questions[0].Class != dnsmessage.ClassINET|1<<15 || questions[0].Name.String() != types[0]+".local." {
			t.Fatalf("questions = %v err = %v", questions, err)
		}
	}
}

func TestServiceTypeAndHostLabel(t *testing.T) {
	for instance, want := range map[string]string{"my nas._ssh._tcp.local.": "_ssh._tcp", "a.b._http._tcp.local.": "_http._tcp", "_ssh._tcp.local.": "", "x._hap._udp.local.": "_hap._udp", "x.ssh._tcp.local.": ""} {
		if got, _ := serviceType(instance); got != want {
			t.Errorf("serviceType(%q) = %q, want %q", instance, got, want)
		}
	}
	if hostLabel("nas.local.") != "nas" || hostLabel("nas.example.test.") != "nas.example.test" {
		t.Fatal("hostLabel")
	}
}

func TestMergeFiltersAndBounds(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:01")
	table := []neighbor{{netip.MustParseAddr("192.168.1.20"), mac}, {netip.MustParseAddr("192.168.1.10"), mac}, {netip.MustParseAddr("192.168.1.255"), mac},
		{netip.MustParseAddr("169.254.169.254"), mac}, {netip.MustParseAddr("fe80::1"), mac}, {netip.MustParseAddr("127.0.0.1"), mac}}
	hints := map[netip.Addr]*mdnsHint{netip.MustParseAddr("192.168.1.20"): {services: []wire.MDNSService{{Type: "_ssh._tcp", Port: 22}}}, netip.MustParseAddr("192.168.1.5"): {},
		netip.MustParseAddr("203.0.113.7"): {}} // off this machine's subnets: dropped
	now := time.Now().UTC()
	got := merge(table, hints, own, now)
	if len(got) != 2 || got[0].IP != "192.168.1.5" || got[1].IP != "192.168.1.20" || got[1].MAC != "aa:bb:cc:dd:ee:01" ||
		!slices.Equal(got[1].Sources, []string{"arp", "mdns"}) || got[0].MAC != "" || !got[0].LastSeen.Equal(now) {
		t.Fatalf("merged = %+v", got)
	}
	var many []neighbor
	for addr := netip.MustParseAddr("10.0.0.1"); len(many) < MaxItems+50; addr = addr.Next() {
		many = append(many, neighbor{addr, mac})
	}
	if got := merge(many, nil, own, now); len(got) != MaxItems {
		t.Fatalf("merge kept %d items, want %d", len(got), MaxItems)
	}
	// Hostile long names cannot push the report past the server's body limit.
	wide := merge(many, nil, own, now)
	for i := range wide {
		for index := range MaxNames {
			wide[i].Names = append(wide[i].Names, strings.Repeat(string(rune('a'+index)), 250))
		}
	}
	got = bounded(wide)
	encoded, _ := json.Marshal(got)
	if len(got) == 0 || len(got) == MaxItems || len(encoded) > MaxReport+len(got)+2 {
		t.Fatalf("report of %d items is %d bytes", len(got), len(encoded))
	}
}

func TestLookupFindsOnlyOwnNetworkHosts(t *testing.T) {
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:01")
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.5/24")}
	nas, far := netip.MustParseAddr("192.168.1.20"), netip.MustParseAddr("10.0.0.20")
	rows := []neighbor{{far, mac}}
	greeted := 0
	table := func() ([]neighbor, error) { return rows, nil }
	answer := func(_ context.Context, target netip.Addr) error {
		greeted++
		rows = append(rows, neighbor{target, mac})
		return nil
	}
	for target, want := range map[netip.Addr]string{nas: "aa:bb:cc:dd:ee:01", far: "", netip.MustParseAddr("192.168.1.5"): ""} {
		if got, err := lookup(context.Background(), target, own, table, answer); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", target, got, err, want)
		}
	}
	if greeted != 1 {
		t.Errorf("greeted %d hosts, want only the one not yet in the table", greeted)
	}
	silent := netip.MustParseAddr("192.168.1.21")
	if got, err := lookup(context.Background(), silent, own, table, func(context.Context, netip.Addr) error { return nil }); err != nil || got != "" {
		t.Errorf("a host that is off: %q %v", got, err)
	}
}

func TestWarmTargetsBounds(t *testing.T) {
	small := warmTargets([]netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")})
	if len(small) != 253 || slices.Contains(small, netip.MustParseAddr("192.168.1.10")) || slices.Contains(small, netip.MustParseAddr("192.168.1.0")) || slices.Contains(small, netip.MustParseAddr("192.168.1.255")) {
		t.Fatalf("/24 warm = %d targets", len(small))
	}
	if got := warmTargets([]netip.Prefix{netip.MustParsePrefix("10.1.2.3/22")}); len(got) != 1021 || got[0].String() != "10.1.0.1" {
		t.Fatalf("/22 warm = %d targets from %v", len(got), got[0])
	}
	// A /16 warms only the /24 around the machine; public and IPv6 subnets are never warmed; the total is bounded.
	if got := warmTargets([]netip.Prefix{netip.MustParsePrefix("172.16.5.9/16")}); len(got) != 253 || got[0].String() != "172.16.5.1" {
		t.Fatalf("/16 warm = %d targets", len(got))
	}
	if got := warmTargets([]netip.Prefix{netip.MustParsePrefix("203.0.113.9/24"), netip.MustParsePrefix("fd12::1/64"), netip.MustParsePrefix("192.168.9.9/32")}); len(got) != 0 {
		t.Fatalf("warmed %d non-private targets", len(got))
	}
	all := warmTargets([]netip.Prefix{netip.MustParsePrefix("10.1.2.3/22"), netip.MustParsePrefix("10.9.0.3/22")})
	if len(all) != MaxItems {
		t.Fatalf("total warm = %d, want %d", len(all), MaxItems)
	}
}

func TestMagicPacketBytes(t *testing.T) {
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:01")
	packet, err := MagicPacket(mac)
	if err != nil || len(packet) != 102 || !bytes.Equal(packet[:6], bytes.Repeat([]byte{0xff}, 6)) {
		t.Fatalf("packet = %x err = %v", packet, err)
	}
	for copyIndex := range 16 {
		if !bytes.Equal(packet[6+copyIndex*6:12+copyIndex*6], mac) {
			t.Fatalf("copy %d = %x", copyIndex, packet[6+copyIndex*6:12+copyIndex*6])
		}
	}
	if _, err := MagicPacket(net.HardwareAddr{1, 2, 3}); err == nil {
		t.Fatal("short MAC accepted")
	}
}

func TestWakeRoutePicksTheTargetSubnetBroadcast(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("10.0.0.5/24"), netip.MustParsePrefix("192.168.1.10/23"), netip.MustParsePrefix("fd12::1/64")}
	source, broadcast, err := wakeRoute(netip.MustParseAddr("192.168.0.77"), own)
	if err != nil || source.String() != "192.168.1.10" || broadcast.String() != "192.168.1.255" {
		t.Fatalf("source=%v broadcast=%v err=%v", source, broadcast, err)
	}
	if _, _, err := wakeRoute(netip.MustParseAddr("172.16.0.9"), own); err == nil {
		t.Fatal("a target outside every subnet got a route")
	}
	if _, _, err := wakeRoute(netip.MustParseAddr("127.0.0.5"), append(own, netip.MustParsePrefix("127.0.0.1/8"))); !errors.Is(err, ErrRefusedTarget) {
		t.Fatalf("loopback wake target: %v", err)
	}
}

func TestBroadcast(t *testing.T) {
	for prefix, want := range map[string]string{"192.168.1.10/24": "192.168.1.255", "10.0.0.1/8": "10.255.255.255", "172.16.5.4/30": "172.16.5.7"} {
		if got := Broadcast(netip.MustParsePrefix(prefix)); got.String() != want {
			t.Errorf("Broadcast(%s) = %s, want %s", prefix, got, want)
		}
	}
}

// One device's odd announcement never costs the whole scan: the report built from it still passes the server's check.
func TestMergeDropsOnlyTheHintsTheServerRefuses(t *testing.T) {
	services := []wire.MDNSService{{Type: "_my_app._tcp", Port: 80}, {Type: "_ssh._tcp", Port: 22}}
	for port := 1000; port < 1040; port++ {
		services = append(services, wire.MDNSService{Type: "_http._tcp", Port: port})
	}
	host := netip.MustParseAddr("192.168.1.20")
	hints := map[netip.Addr]*mdnsHint{host: {services: services}, netip.AddrFrom16(host.As16()): {}}
	now := time.Now().UTC()
	got := merge(nil, hints, []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}, now)
	if len(got) != 1 || len(got[0].MDNSServices) != wire.MaxMDNSServices || got[0].MDNSServices[0].Port != 22 {
		t.Fatalf("merged %+v", got)
	}
	if _, err := wire.ValidateDiscoveryReport(wire.DiscoveryReport{RequestedAt: now, Items: got}); err != nil {
		t.Fatalf("the server refuses the report: %v", err)
	}
	text := wire.ReportText("resolve nas: no such host\n" + strings.Repeat("é", 400))
	if _, err := wire.ValidateDiscoveryReport(wire.DiscoveryReport{RequestedAt: now, Error: text}); err != nil {
		t.Fatalf("the server refuses the error text %q: %v", text, err)
	}
}

// A scan that sees no one but the router greets the network once by itself; one that sees hosts, or was asked to greet, does
// not do it again.
func TestScanLooksHarderByItselfWhenTheTableIsEmpty(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:01")
	rows := func(ips ...string) (rows []neighbor) {
		for _, ip := range ips {
			rows = append(rows, neighbor{netip.MustParseAddr(ip), mac})
		}
		return rows
	}
	full := rows("192.168.1.1", "192.168.1.20", "192.168.1.30")
	for name, tc := range map[string]struct {
		warm          bool
		before, after []neighbor
		greets, found int
	}{
		"empty table":      {before: nil, after: full, greets: 1, found: 3},
		"only the router":  {before: rows("192.168.1.1"), after: full, greets: 1, found: 3},
		"nobody at all":    {before: nil, after: nil, greets: 1, found: 0},
		"hosts were there": {before: full, after: full, greets: 0, found: 3},
		"asked to greet":   {warm: true, before: nil, after: rows("192.168.1.20"), greets: 1, found: 1},
	} {
		greets := 0
		found, err := scan(context.Background(), tc.warm, own, sources{
			greet: func(context.Context) error { greets++; return nil },
			mdns:  func(context.Context, bool) (map[netip.Addr]*mdnsHint, error) { return nil, nil },
			table: func() ([]neighbor, error) {
				if greets == 0 {
					return tc.before, nil
				}
				return tc.after, nil
			},
			names: quietNamer(),
		})
		if err != nil || len(found) != tc.found || greets != tc.greets {
			t.Errorf("%s: %d hosts after %d greetings (%v), want %d after %d", name, len(found), greets, err, tc.found, tc.greets)
		}
	}
}

// What the table still holds cannot be reached either, so a blocked scan says so and shows nothing.
func TestScanSaysWhenMacOSBlocksTheNetwork(t *testing.T) {
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:01")
	found, err := scan(context.Background(), false, []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}, sources{
		mdns:  func(context.Context, bool) (map[netip.Addr]*mdnsHint, error) { return nil, ErrLocalNetworkBlocked },
		table: func() ([]neighbor, error) { return []neighbor{{netip.MustParseAddr("192.168.1.20"), mac}}, nil },
		names: quietNamer(),
	})
	if found != nil || !errors.Is(err, ErrLocalNetworkBlocked) {
		t.Fatalf("found %v, err %v", found, err)
	}
	// The whole instruction reaches the person: the report is not cut.
	if text := wire.ReportText(err.Error()); text != err.Error() || !strings.Contains(text, "Privacy & Security > Local Network") {
		t.Fatalf("reported as %q", text)
	}
}

func TestMDNSIgnoresWhatIsNotAnAnswer(t *testing.T) {
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{}) // a query that carries records
	_ = builder.StartAnswers()
	_ = builder.AResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("nas.local."), Class: dnsmessage.ClassINET}, dnsmessage.AResource{A: [4]byte{192, 168, 1, 20}})
	packet, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	answers := newMDNSAnswers()
	answers.add(netip.MustParseAddr("192.168.1.20"), packet)
	if len(answers.hints()) != 0 {
		t.Fatalf("hints = %v", answers.hints())
	}
}

// paperboatd reads these packets as root on a Mac: whatever a device sends, the scan ends within its bounds with a report the
// server takes.
func FuzzMDNSAnswers(f *testing.F) {
	query, err := mdnsQuery(mdnsNameTypes)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(query, query)
	f.Add([]byte{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 3, 'n', 'a', 's', 5, 'l', 'o', 'c', 'a', 'l', 0, 0, 1, 0, 1, 0, 0, 0, 120, 0, 4, 192, 168, 1, 20}, []byte{0, 0, 0x84, 0})
	f.Add([]byte{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4, 1, 2, 3, 4}, []byte{}) // a name that points at itself
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}
	f.Fuzz(func(t *testing.T, first, second []byte) {
		answers := newMDNSAnswers()
		answers.add(netip.MustParseAddr("192.168.1.20"), first)
		answers.add(netip.MustParseAddr("192.168.1.30"), second)
		if answers.pairs > maxRecords {
			t.Fatalf("kept %d records", answers.pairs)
		}
		now := time.Now().UTC()
		hints := answers.hints()
		items := merge(nil, hints, own, now)
		quietNamer().name(t.Context(), items, own, hints, nil, true, now)
		if _, err := wire.ValidateDiscoveryReport(wire.DiscoveryReport{RequestedAt: now, Items: items}); err != nil {
			t.Fatalf("the server refuses the report: %v", err)
		}
	})
}

// Seen from Windows, one computer had three rows: its IPv4 address and two IPv6 ones, and only some carried its name.
func TestADeviceWithSeveralAddressesIsOneRow(t *testing.T) {
	row := func(ip, mac string, names ...string) wire.Neighbor {
		return wire.Neighbor{IP: ip, MAC: mac, Names: names, Sources: []string{"arp"}}
	}
	got := oneRow([]wire.Neighbor{
		row("192.168.1.5", "aa:aa:aa:aa:aa:05"), row("192.168.1.6", "aa:aa:aa:aa:aa:06"), row("192.168.1.7", "aa:aa:aa:aa:aa:06"), row("192.168.1.8", ""),
		row("fd00::5", "aa:aa:aa:aa:aa:05", "apple"), row("fd00::55", "aa:aa:aa:aa:aa:05", "apple", "apple.lan"),
		row("fd00::6", "aa:aa:aa:aa:aa:06"), row("fd00::9", "aa:aa:aa:aa:aa:09"), row("fd00::a", ""),
	})
	var ips []string
	for _, n := range got {
		ips = append(ips, n.IP)
	}
	if want := []string{"192.168.1.5", "192.168.1.6", "192.168.1.7", "192.168.1.8", "fd00::6", "fd00::9", "fd00::a"}; !slices.Equal(ips, want) {
		t.Fatalf("rows %v, want %v", ips, want)
	}
	if !slices.Equal(got[0].Names, []string{"apple", "apple.lan"}) || !slices.Equal(got[0].Sources, []string{"arp"}) {
		t.Fatalf("the device lost what its other addresses told: %+v", got[0])
	}
}
