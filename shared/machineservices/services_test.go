package machineservices

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestServiceTargetsCanonicalAndRefused(t *testing.T) {
	type want struct {
		kind, target string
		port         int
		err          error
	}
	for in, w := range map[string]want{
		"8080":               {KindPort, "", 8080, nil},
		"0":                  {err: ErrInvalid},
		"65536":              {err: ErrInvalid},
		"080":                {err: ErrInvalid},
		"192.168.1.10":       {KindHost, "192.168.1.10", 0, nil},
		"::ffff:192.168.1.9": {KindHost, "192.168.1.9", 0, nil},
		"fd00::5":            {KindHost, "fd00::5", 0, nil},
		"NAS.Home.Example.":  {KindHost, "nas.home.example", 0, nil},
		"10.0.0.0/24":        {KindSubnet, "10.0.0.0/24", 0, nil},
		"fd00:1::/64":        {KindSubnet, "fd00:1::/64", 0, nil},
		// refused: blocked addresses and names Paperboat never resolves
		"127.0.0.1":          {err: ErrTargetRefused},
		"127.100.128.5":      {err: ErrTargetRefused},
		"::1":                {err: ErrTargetRefused},
		"169.254.169.254":    {err: ErrTargetRefused},
		"::ffff:169.254.1.1": {err: ErrTargetRefused},
		"100.100.100.200":    {err: ErrTargetRefused},
		"fd00:ec2::254":      {err: ErrTargetRefused},
		"fe80::1":            {err: ErrTargetRefused},
		"0.0.0.0":            {err: ErrTargetRefused},
		"::":                 {err: ErrTargetRefused},
		"224.0.0.251":        {err: ErrTargetRefused},
		"ff02::fb":           {err: ErrTargetRefused},
		"255.255.255.255":    {err: ErrTargetRefused},
		"printer.local":      {err: ErrTargetRefused},
		"nas.lan":            {err: ErrTargetRefused},
		"localhost":          {err: ErrTargetRefused},
		"a.localhost":        {err: ErrTargetRefused},
		"nas":                {err: ErrTargetRefused},
		"169.254.0.0/16":     {err: ErrTargetRefused},
		"100.100.100.0/24":   {err: ErrTargetRefused},
		"127.0.0.0/16":       {err: ErrTargetRefused},
		"fe80::/64":          {err: ErrTargetRefused},
		// malformed
		"fe80::1%eth0":                    {err: ErrInvalid},
		"10.0.0.300":                      {err: ErrInvalid},
		"10.0.0.1/24":                     {err: ErrInvalid},
		"10.0.0.0/8":                      {err: ErrInvalid},
		"fd00::/32":                       {err: ErrInvalid},
		"::ffff:10.0.0.0/120":             {err: ErrInvalid},
		"FD00:1::/64":                     {err: ErrInvalid},
		"a_b.example":                     {err: ErrInvalid},
		"-a.example":                      {err: ErrInvalid},
		"":                                {err: ErrInvalid},
		strings.Repeat("a.", 127) + "com": {err: ErrInvalid},
	} {
		kind, port, target, err := ParseTarget(in)
		if !errors.Is(err, w.err) || (w.err == nil && (kind != w.kind || port != w.port || target != w.target)) {
			t.Errorf("ParseTarget(%q) = %q %d %q %v, want %+v", in, kind, port, target, err, w)
		}
	}
}

func TestCanonicalPorts(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "22": "22", "80,22": "22,80", "8000-8100,8050-8200,22": "22,8000-8200",
		"21,22,23": "21-23", "443,443": "443", "1-1024": "1-1024",
		"53/udp,53,443/udp,80,8000-8002/udp,8003/udp,54/udp": "53,80,53-54/udp,443/udp,8000-8003/udp",
	} {
		if got, err := CanonicalPorts(in); err != nil || got != want {
			t.Errorf("CanonicalPorts(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	many := make([]string, MaxPortRanges+1)
	for i := range many {
		many[i] = strconv.Itoa(i*2 + 1)
	}
	for _, in := range []string{"all", "ALL", "1-65535", "1-1025", "0", "65536", "022", "+22", "22 ", "22,", "30-20", "a", "-22", "1-2-3", "53/tcp", "/udp", "53/udp/udp", "udp/53", "53/UDP", "1-600,1-600/udp",
		strings.Join(many, ","), strings.Repeat("1,", 600) + "1"} {
		if got, err := CanonicalPorts(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("CanonicalPorts(%q) = %q %v, want ErrInvalid", in, got, err)
		}
	}
}

func TestAddAndRemovePorts(t *testing.T) {
	for _, c := range []struct{ set, add, remove, want string }{
		{"", "22", "", "22"},
		{"22,80", "81,8000-8100", "", "22,80-81,8000-8100"},
		{"22,8000-8100", "", "8050", "22,8000-8049,8051-8100"},
		{"22,8000-8100", "", "8000-8100,22", ""},
		{"22,80", "", "443", "22,80"},
		{"20-30", "", "10-25", "26-30"},
		{"53", "53/udp", "", "53,53/udp"},
		{"53,53/udp", "", "53", "53/udp"},
		{"53,50-60/udp", "", "53/udp", "53,50-52/udp,54-60/udp"},
	} {
		got, err := AddPorts(c.set, c.add)
		if err == nil {
			got, err = RemovePorts(got, c.remove)
		}
		if err != nil || got != c.want {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	if _, err := AddPorts("1-1000", "2000-2100"); !errors.Is(err, ErrInvalid) {
		t.Errorf("more than MaxServicePorts: %v", err)
	}
	if _, err := RemovePorts("22", "x"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad remove: %v", err)
	}
}

func TestSplitPorts(t *testing.T) {
	for set, want := range map[string][2]string{"": {}, "22,80-81": {"22,80-81", ""}, "53/udp": {"", "53"}, "53,53/udp,100-110/udp": {"53", "53,100-110"}} {
		if tcp, udp := SplitPorts(set); tcp != want[0] || udp != want[1] {
			t.Errorf("SplitPorts(%q) = %q %q", set, tcp, udp)
		}
	}
	if HasPort("22,53/udp", 53) || !HasPort("53,53/udp", 53) {
		t.Error("HasPort must read TCP ports only")
	}
}

func TestServiceNames(t *testing.T) {
	device := ServiceNames("test", ScopeTopLevel, []string{"studio"})
	for _, c := range []struct {
		scope string
		under []string
		want  string
	}{
		{ScopeMachine, []string{"studio"}, "coolify.studio"},
		{ScopeTopLevel, []string{"studio"}, "coolify coolify.studio"},
		{ScopeTopLevel, device, "coolify coolify.test coolify.test.studio"},
		{ScopeMachine, device, "coolify.test coolify.test.studio"},
	} {
		if got := strings.Join(ServiceNames("coolify", c.scope, c.under), " "); got != c.want {
			t.Errorf("%s under %v: %s, want %s", c.scope, c.under, got, c.want)
		}
	}
}

func TestValidateServicePublish(t *testing.T) {
	ok := []ServicePublish{
		{Name: "app", Kind: KindPort, Port: 8080, MachineID: "m"},
		{Name: "app", Kind: KindPort, Port: 8080, Scope: ScopeAllMachines},
		{Name: "nas", Kind: KindHost, Target: "192.168.1.10", MachineID: "m"},
		{Name: "nas", Kind: KindHost, Target: "192.168.1.10", Scope: ScopeTopLevel, MachineID: "m"},
		{Name: "lan", Kind: KindSubnet, Target: "10.0.0.0/24", Ports: "443,22", MachineID: "m"},
		{Name: "web", Kind: KindHostPort, On: "pn_1", Port: 8000, MachineID: "m"},
	}
	for _, in := range ok {
		if got, err := ValidateServicePublish(in); err != nil || got.Scope != in.Scope { // the default is the server's choice
			t.Errorf("ValidateServicePublish(%+v) = %+v %v", in, got, err)
		}
	}
	if got, _ := ValidateServicePublish(ok[4]); got.Ports != "22,443" {
		t.Errorf("ports not canonical: %q", got.Ports)
	}
	bad := map[ServicePublish]error{
		{Name: "8080", Kind: KindPort, Port: 8080, MachineID: "m"}:                                   ErrInvalid,
		{Name: "App", Kind: KindHost, Target: "10.0.0.1", MachineID: "m"}:                            ErrInvalid,
		{Name: "app", Kind: "device", Target: "10.0.0.1", MachineID: "m"}:                            ErrInvalid,
		{Name: "app", Kind: KindPort, MachineID: "m"}:                                                ErrInvalid,
		{Name: "app", Kind: KindPort, Port: 80, Target: "10.0.0.1", MachineID: "m"}:                  ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "10.0.0.1", Port: 80, MachineID: "m"}:                  ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "10.0.0.1", Scope: ScopeAllMachines, MachineID: "m"}:   ErrInvalid,
		{Name: "app", Kind: KindSubnet, Target: "10.0.0.0/24", Scope: ScopeTopLevel, MachineID: "m"}: ErrInvalid,
		{Name: "web", Kind: KindHostPort, Port: 8000, MachineID: "m"}:                                ErrInvalid,
		{Name: "web", Kind: KindHostPort, On: "pn_1", Port: 80, Target: "127.0.0.1", MachineID: "m"}: ErrTargetRefused,
		{Name: "app", Kind: KindHost, Target: "10.0.0.1"}:                                            ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "10.0.0.1", Ports: "0", MachineID: "m"}:                ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "10.0.0.1", Ports: "all", MachineID: "m"}:              ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "127.0.0.1", MachineID: "m"}:                           ErrTargetRefused,
		{Name: "app", Kind: KindSubnet, Target: "169.254.0.0/16", MachineID: "m"}:                    ErrTargetRefused,
		{Name: "app", Kind: KindSubnet, Target: "192.168.1.10", MachineID: "m"}:                      ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "10.0.0.0/24", MachineID: "m"}:                         ErrInvalid,
		{Name: "app", Kind: KindHost, Target: "printer.local", Ports: "631", MachineID: "m"}:         ErrTargetRefused,
		{Name: strings.Repeat("a", 64), Kind: KindHost, Target: "10.0.0.1", MachineID: "m"}:          ErrInvalid,
		{Name: "app", Kind: KindSubnet, Target: "10.0.0.0/24", Scope: ScopeAllMachines, Ports: "1"}:  ErrInvalid,
	}
	for in, want := range bad {
		if _, err := ValidateServicePublish(in); !errors.Is(err, want) {
			t.Errorf("ValidateServicePublish(%+v) = %v, want %v", in, err, want)
		}
	}
}

func TestDefaultServiceName(t *testing.T) {
	for _, c := range []struct {
		kind, target string
		hints        []string
		want         string
	}{
		{KindHost, "192.168.1.10", nil, "host-10"},
		{KindHost, "192.168.1.10", []string{"Office Printer.local"}, "office-printer"},
		{KindHost, "192.168.1.10", []string{"..", "1234", "nas"}, "nas"},
		{KindHost, "fd00::1:ab", nil, "host-ab"},
		{KindHost, "nas.home.example", nil, "nas"},
		{KindHost, "123.home.example", nil, "host-123-home-example"},
		{KindSubnet, "10.0.1.0/24", nil, "net-10-0-1-0-24"},
		{KindSubnet, "fd00:1::/64", nil, "net-fd00-1-64"},
	} {
		got := DefaultName(c.kind, c.target, c.hints)
		if got != c.want || !ValidPortName(got) {
			t.Errorf("DefaultName(%s,%s,%v) = %q, want %q", c.kind, c.target, c.hints, got, c.want)
		}
	}
}

func TestValidateDiscoveryReport(t *testing.T) {
	now := time.Now().UTC()
	good := Neighbor{IP: "::ffff:192.168.1.10", MAC: "AA-BB-CC-DD-EE-FF", Vendor: "Synology", Names: []string{"NAS Office"}, Sources: []string{"arp", "mdns"},
		MDNSServices: []MDNSService{{Type: "_ssh._tcp", Port: 22}}, PublishedServiceID: "pn_forged", LastSeen: now}
	got, err := ValidateDiscoveryReport(DiscoveryReport{RequestedAt: now, Items: []Neighbor{good, {IP: "10.0.0.2", Sources: []string{"arp"}, LastSeen: now}}})
	if err != nil {
		t.Fatal(err)
	}
	n := got.Items[0]
	if n.IP != "192.168.1.10" || n.MAC != "aa:bb:cc:dd:ee:ff" || n.PublishedServiceID != "" || got.Items[1].Names == nil || got.Items[1].MDNSServices == nil {
		t.Fatalf("not canonical: %+v", got.Items)
	}
	if _, err = ValidateDiscoveryReport(DiscoveryReport{RequestedAt: now, Error: "no permission to read the neighbour table"}); err != nil {
		t.Fatal(err)
	}
	probe := func(f func(*ProbeReport)) DiscoveryReport {
		p := ProbeReport{ServiceID: "pn_1", Target: "10.0.0.2", RequestedAt: now, OpenPorts: []int{22, 443}}
		f(&p)
		return DiscoveryReport{Probe: &p}
	}
	if _, err = ValidateDiscoveryReport(probe(func(*ProbeReport) {})); err != nil {
		t.Fatal(err)
	}
	mutate := func(f func(*Neighbor)) DiscoveryReport {
		n := good
		n.Names, n.Sources, n.MDNSServices = append([]string{}, good.Names...), append([]string{}, good.Sources...), append([]MDNSService{}, good.MDNSServices...)
		f(&n)
		return DiscoveryReport{RequestedAt: now, Items: []Neighbor{n}}
	}
	tooMany := make([]Neighbor, MaxNeighbors+1)
	for i := range tooMany {
		tooMany[i] = Neighbor{IP: "10.1." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256), Sources: []string{"arp"}, LastSeen: now}
	}
	for name, in := range map[string]DiscoveryReport{
		"no request time":    {Items: []Neighbor{good}},
		"too many":           {RequestedAt: now, Items: tooMany},
		"duplicate ip":       {RequestedAt: now, Items: []Neighbor{good, {IP: "192.168.1.10", Sources: []string{"arp"}, LastSeen: now}}},
		"error and items":    {RequestedAt: now, Error: "x", Items: []Neighbor{good}},
		"control in error":   {RequestedAt: now, Error: "a\x1bb"},
		"bad ip":             mutate(func(n *Neighbor) { n.IP = "10.0.0" }),
		"zone":               mutate(func(n *Neighbor) { n.IP = "fe80::1%eth0" }),
		"bad mac":            mutate(func(n *Neighbor) { n.MAC = "zz:bb:cc:dd:ee:ff" }),
		"eui64 mac":          mutate(func(n *Neighbor) { n.MAC = "aa:bb:cc:dd:ee:ff:00:11" }),
		"long vendor":        mutate(func(n *Neighbor) { n.Vendor = strings.Repeat("v", 65) }),
		"many names":         mutate(func(n *Neighbor) { n.Names = make([]string, 9); n.Names[0] = "x" }),
		"empty name":         mutate(func(n *Neighbor) { n.Names = []string{""} }),
		"long name":          mutate(func(n *Neighbor) { n.Names = []string{strings.Repeat("n", 254)} }),
		"control name":       mutate(func(n *Neighbor) { n.Names = []string{"a\nb"} }),
		"no source":          mutate(func(n *Neighbor) { n.Sources = nil }),
		"bad source":         mutate(func(n *Neighbor) { n.Sources = []string{"scan"} }),
		"dup source":         mutate(func(n *Neighbor) { n.Sources = []string{"arp", "arp"} }),
		"bad mdns type":      mutate(func(n *Neighbor) { n.MDNSServices = []MDNSService{{Type: "ssh", Port: 22}} }),
		"bad mdns port":      mutate(func(n *Neighbor) { n.MDNSServices = []MDNSService{{Type: "_ssh._tcp", Port: 0}} }),
		"no last seen":       mutate(func(n *Neighbor) { n.LastSeen = time.Time{} }),
		"probe and items":    {Items: []Neighbor{good}, Probe: probe(func(*ProbeReport) {}).Probe},
		"probe no service":   probe(func(p *ProbeReport) { p.ServiceID = "" }),
		"probe no target":    probe(func(p *ProbeReport) { p.Target = "" }),
		"probe no time":      probe(func(p *ProbeReport) { p.RequestedAt = time.Time{} }),
		"probe bad port":     probe(func(p *ProbeReport) { p.OpenPorts = []int{0} }),
		"probe bad udp port": probe(func(p *ProbeReport) { p.OpenUDPPorts = []int{65536} }),
		"probe many ports":   probe(func(p *ProbeReport) { p.OpenPorts = make([]int, 65) }),
		"probe error+open":   probe(func(p *ProbeReport) { p.Error = "unreachable" }),
	} {
		if _, err := ValidateDiscoveryReport(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestPortListIsAListInJSON(t *testing.T) {
	for text, want := range map[PortList]string{"": `[]`, "22": `[22]`, "22,8000-8100,53/udp": `[22,"8000-8100","53/udp"]`} {
		got, err := json.Marshal(text)
		var back PortList
		if err != nil || string(got) != want || json.Unmarshal(got, &back) != nil || back != text {
			t.Errorf("%q: %s %v, back %q", text, got, err, back)
		}
	}
	for _, bad := range []string{`"22,80"`, `22`, `["22,80"]`, `[""]`, `[null]`, `[1.5]`, `[{}]`} {
		var ports PortList
		if err := json.Unmarshal([]byte(bad), &ports); err == nil || !strings.Contains(err.Error(), `like [22, 80, "8000-8100", "53/udp"]`) {
			t.Errorf("%s: %q %v", bad, ports, err)
		}
	}
}
