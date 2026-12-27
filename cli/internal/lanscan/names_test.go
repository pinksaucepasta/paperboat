package lanscan

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"golang.org/x/net/dns/dnsmessage"
)

var (
	homeNet  = []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}
	routerIP = netip.MustParseAddr("192.168.1.1")
	phoneIP  = netip.MustParseAddr("192.168.1.20")
)

// quietNamer is a network where nobody answers anything.
func quietNamer() *namer {
	return &namer{known: map[string]*remembered{}, gateways: func() ([]netip.Addr, error) { return nil, nil },
		ssdp: func(context.Context, []netip.Prefix) map[netip.Addr]facts { return nil },
		dns: func(_ context.Context, _ netip.Addr, targets []netip.Addr) (map[netip.Addr]string, map[netip.Addr]bool) {
			asked := map[netip.Addr]bool{}
			for _, ip := range targets {
				asked[ip] = true
			}
			return nil, asked
		},
		netbios: func(context.Context, []netip.Addr) map[netip.Addr]string { return nil }}
}

func TestReadableKeepsWhatAPersonWouldRecognise(t *testing.T) {
	for in, want := range map[string]string{
		"Living Room TV": "Living Room TV", "[TV] Samsung 7 Series (55)": "[TV] Samsung 7 Series (55)", "DESKTOP-4F2A91C": "DESKTOP-4F2A91C", "raspberrypi": "raspberrypi",
		"192.168.1.5 - Sonos Play:1 - RINCON_7828CA0E1E1801400": "Sonos Play:1", "Philips Hue - 1A2B3C": "Philips Hue", "Philips hue (192.168.1.7)": "Philips hue",
		"shellyplug-s-a4cf12f45678": "shellyplug-s", "box [aa:bb:cc:dd:ee:01]": "box", "HP LaserJet (A1B2C3D4E5F6)": "HP LaserJet",
		"9f1c2a34-1b2c-4d5e-8f90-0123456789ab": "", "android-1a2b3c4d5e6f7a8b": "", "87A1F0C2D4E6": "", "8A1B2C3D": "", "12345678": "", "localhost": "", "???": "",
		"a\u202egnp.exe\x00": "agnp.exe",
	} {
		if got := readable(in); got != want {
			t.Errorf("readable(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMadeUpNames(t *testing.T) {
	ip := netip.MustParseAddr("192.168.1.5")
	for name, want := range map[string]bool{"ip-192-168-1-5.example.test": true, "192.168.1.5": true, "5.1.168.192.example.test": true, "host-192-168-001-005": true,
		"c0a80105": true, "dhcp-5": true, "host5": true, "nas": false, "pixel-5": false, "ip-192-168-1-50": false, "dhcp-50": false, "desktop-4f2a91c": false} {
		if got := madeUp(name, ip); got != want {
			t.Errorf("madeUp(%q) = %v", name, got)
		}
	}
}

func TestMakersOf(t *testing.T) {
	macs := map[string]string{"b8:27:eb:00:00:01": "Raspberry Pi", "00:1b:63:00:00:01": "Apple", "ba:27:eb:00:00:01": "", "01:00:5e:00:00:fb": ""}
	var in []net.HardwareAddr
	for text := range macs {
		mac, _ := net.ParseMAC(text)
		in = append(in, mac)
	}
	got := makersOf(in)
	for text, want := range macs {
		if got[text] != want {
			t.Errorf("%s is made by %q, want %q", text, got[text], want)
		}
	}
}

func BenchmarkMakersOf(b *testing.B) {
	mac, _ := net.ParseMAC("b8:27:eb:00:00:01")
	b.ReportAllocs()
	for b.Loop() {
		makersOf([]net.HardwareAddr{mac})
	}
}

func TestDefaultGatewaysOfLinux(t *testing.T) {
	table := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\neth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" +
		"tun0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\nwlan0\t00000000\tzz\t0003\nbroken\n"
	if got := parseProcRoute(strings.NewReader(table)); !slices.Equal(got, []netip.Addr{routerIP}) {
		t.Fatalf("gateways %v", got)
	}
}

func instancePacket(t *testing.T, instance string, port uint16, host string, ip netip.Addr, txt ...string) []byte {
	return mdnsResponse(t, func(b *dnsmessage.Builder) {
		header := func(name string, kind dnsmessage.Type) dnsmessage.ResourceHeader {
			return dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: kind, Class: dnsmessage.ClassINET}
		}
		_, kind, _ := strings.Cut(instance, "._")
		_ = b.PTRResource(header("_"+kind, dnsmessage.TypePTR), dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(instance)})
		_ = b.TXTResource(header(instance, dnsmessage.TypeTXT), dnsmessage.TXTResource{TXT: append(txt, "id=1")})
		if port != 0 {
			_ = b.SRVResource(header(instance, dnsmessage.TypeSRV), dnsmessage.SRVResource{Target: dnsmessage.MustNewName(host), Port: port})
			_ = b.AResource(header(host, dnsmessage.TypeA), dnsmessage.AResource{A: ip.As4()})
		}
	})
}

// What each kind of device announces, as real ones do, and the best name and model read from it.
func TestMDNSNamesByType(t *testing.T) {
	const id = "9f1c2a34-1b2c-4d5e-8f90-0123456789ab"
	for instance, tc := range map[string]struct{ host, txt, name, model, kind string }{
		"Chromecast-0123456789abcdef0123456789abcdef._googlecast._tcp.local.": {host: id + ".local.", txt: "fn=Bedroom speaker", name: "Bedroom speaker"},
		"AABBCCDDEEFF@Kitchen._raop._tcp.local.":                              {host: "Kitchen.local.", name: "Kitchen"},
		"RINCON_7828CA0E1E1801400@Den._sonos._tcp.local.":                     {host: "Sonos-7828CA0E1E18.local.", name: "Den", kind: wire.KindSpeaker},
		"Living Room._airplay._tcp.local.":                                    {host: "Living-Room.local.", txt: "model=AppleTV11,1", name: "Living Room", model: "AppleTV"},
		"Philips TV._androidtvremote2._tcp.local.":                            {host: "Android.local.", name: "Philips TV", kind: wire.KindTV},
		"HP LaserJet M110w (1A2B3C)._ipp._tcp.local.":                         {host: "HP1A2B3C.local.", txt: "ty=HP LaserJet M110w", name: "HP LaserJet M110w (1A2B3C)", model: "HP LaserJet M110w", kind: wire.KindPrinter},
		"HP LaserJet @ desk._ipp._tcp.local.":                                 {host: "desk.local.", name: "desk", kind: wire.KindPrinter},
		"0123456789ABCDEF-0000000000000001._matter._tcp.local.":               {host: "0123456789AB.local."},
		"garden._esphomelib._tcp.local.":                                      {host: "garden.local.", txt: "friendly_name=Garden pump", name: "Garden pump"},
		"desk [aa:bb:cc:dd:ee:01]._workstation._tcp.local.":                   {host: "desk.local.", name: "desk"},
	} {
		answers := newMDNSAnswers()
		answers.add(phoneIP, instancePacket(t, instance, 80, tc.host, phoneIP, tc.txt))
		hint := answers.hints()[phoneIP]
		if hint == nil {
			t.Fatalf("%s: nothing read", instance)
		}
		names, models := append(ranked(hint.names), ""), append(ranked(hint.models), "")
		if names[0] != tc.name || models[0] != tc.model || hint.kind != tc.kind || len(hint.services) != 1 && !strings.Contains(instance, "_androidtvremote2") { // a type longer than the 15 a report takes
			t.Errorf("%s: names %q, models %q, kind %q, services %v", instance, names, models, hint.kind, hint.services)
		}
	}
}

func TestMDNSHearsOfOtherTypesAndReadsDottedNames(t *testing.T) {
	answers := newMDNSAnswers()
	answers.add(phoneIP, mdnsResponse(t, func(b *dnsmessage.Builder) {
		for _, kind := range []string{"_ssh._tcp", "_raop._tcp", "_garage._tcp", "_way-too-long-for-a-type._tcp"} {
			_ = b.PTRResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(mdnsAllTypes + ".local."), Class: dnsmessage.ClassINET}, dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(kind + ".local.")})
		}
	}))
	if got := answers.moreTypes(); !slices.Equal(got, []string{"_garage._tcp"}) {
		t.Fatalf("more types %v", got)
	}
	packet := instancePacket(t, "DrX Who._airplay._tcp.local.", 7000, "tv.local.", phoneIP)
	answers.add(phoneIP, []byte(strings.ReplaceAll(string(packet), "DrX", "Dr.")))
	if got := ranked(answers.hints()[phoneIP].names); !slices.Equal(got, []string{"Dr. Who", "tv"}) {
		t.Fatalf("names %q", got)
	}
}

// A router that repeats mDNS between networks does not get the names of the devices behind it.
func TestMDNSRepeaterIsNotTheDevice(t *testing.T) {
	answers := newMDNSAnswers()
	answers.add(routerIP, instancePacket(t, "Kitchen._airplay._tcp.local.", 7000, "kitchen.local.", phoneIP))
	answers.add(routerIP, instancePacket(t, "Office._device-info._tcp.local.", 0, "", phoneIP))
	hints := answers.hints()
	if hints[routerIP] != nil || hints[phoneIP] == nil {
		t.Fatalf("hints %v", hints)
	}
}

func reversePacket(t *testing.T, id uint16, question dnsmessage.Question, answer string) []byte {
	t.Helper()
	message := dnsmessage.Message{Header: dnsmessage.Header{ID: id, Response: true}, Questions: []dnsmessage.Question{question}}
	if answer != "" {
		message.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET}, Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName(answer)}}}
	}
	packet, err := message.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

func TestReverseAnswer(t *testing.T) {
	query, question, err := reverseQuery(7, phoneIP)
	if err != nil || question.Name.String() != "20.1.168.192.in-addr.arpa." {
		t.Fatalf("question %v %v", question, err)
	}
	_, other, _ := reverseQuery(7, routerIP)
	for name, tc := range map[string]struct {
		packet []byte
		want   string
		ours   bool
	}{
		"a name":          {reversePacket(t, 7, question, "Pixel-7.lan."), "Pixel-7", true},
		"no name":         {reversePacket(t, 7, question, ""), "", true},
		"made up":         {reversePacket(t, 7, question, "ip-192-168-1-20.example.test."), "", true},
		"another id":      {reversePacket(t, 8, question, "x.lan."), "", false},
		"another address": {reversePacket(t, 7, other, "x.lan."), "", false},
		"the question":    {query, "", false},
		"cut":             {reversePacket(t, 7, question, "Pixel-7.lan.")[:50], "", true},
		"empty":           {nil, "", false},
	} {
		if got, ours := reverseAnswer(tc.packet, 7, question); got != tc.want || ours != tc.ours {
			t.Errorf("%s: %q %v", name, got, ours)
		}
	}
	names := map[netip.Addr]string{routerIP: "home", phoneIP: "home", netip.MustParseAddr("192.168.1.30"): "nas"}
	if dropShared(names); len(names) != 1 {
		t.Errorf("one name for every address was kept: %v", names)
	}
}

func netbiosPacket(id uint16, rows ...string) []byte {
	packet := binary.BigEndian.AppendUint16(nil, id)
	packet = append(packet, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0)
	packet = append(packet, netbiosQuery(id)[12:46]...)
	packet = append(packet, 0, 0x21, 0, 1, 0, 0, 0, 0, 0, byte(1+18*len(rows)), byte(len(rows)))
	for _, row := range rows {
		packet = append(packet, row...)
	}
	return packet
}

func netbiosRow(name string, suffix, flags byte) string {
	return name + strings.Repeat(" ", 15-len(name)) + string([]byte{suffix, flags, 0})
}

func TestNetBIOSName(t *testing.T) {
	group, desk, files := netbiosRow("WORKGROUP", 0, 0x84), netbiosRow("DESK", 0, 4), netbiosRow("FILES", 0x20, 4)
	for name, tc := range map[string]struct {
		packet []byte
		want   string
	}{
		"a computer":        {netbiosPacket(7, group, files, desk), "DESK"},
		"only file serving": {netbiosPacket(7, group, files), "FILES"},
		"only a group":      {netbiosPacket(7, group), ""},
		"not text":          {netbiosPacket(7, netbiosRow("D\x01SK", 0, 4)), ""},
		"another id":        {netbiosPacket(8, desk), ""},
		"cut":               {netbiosPacket(7, desk)[:60], ""},
		"the question":      {netbiosQuery(7), ""},
		"empty":             {nil, ""},
	} {
		if got := netbiosName(tc.packet, 7); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// Over a socket: one that answers, one that does not.
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		buffer := make([]byte, 100)
		n, from, err := server.ReadFromUDPAddrPort(buffer)
		if err == nil && n == 50 {
			_, _ = server.WriteToUDPAddrPort(netbiosPacket(binary.BigEndian.Uint16(buffer), desk), from)
		}
	}()
	local := netip.MustParseAddr("127.0.0.1")
	if got := netbiosOn(t.Context(), []netip.Addr{local}, server.LocalAddr().(*net.UDPAddr).AddrPort().Port()); got[local] != "DESK" {
		t.Fatalf("asked over a socket: %v", got)
	}
}

func TestSSDPLocationStaysAtTheDevice(t *testing.T) {
	answer := func(location string) []byte {
		return []byte("HTTP/1.1 200 OK\r\nST: upnp:rootdevice\r\nLOCATION: " + location + "\r\n")
	}
	for location, want := range map[string]string{
		"http://192.168.1.20:8060/dd.xml": "http://192.168.1.20:8060/dd.xml", "http://192.168.1.20/d": "http://192.168.1.20:80/d",
		"https://192.168.1.20/d": "", "http://192.168.1.1/d": "", "http://127.0.0.1:80/": "", "http://169.254.169.254/": "", "http://nas.example.test/d": "",
		"http://a:b@192.168.1.20/d": "", "file:///etc/passwd": "", "http://192.168.1.20:0/": "", "http://[::ffff:192.168.1.20]/": "", "": "", "http://192.168.1.20/" + strings.Repeat("a", 600): "",
	} {
		if got := ssdpLocation(answer(location), phoneIP); got != want {
			t.Errorf("%q leads to %q, want %q", location, got, want)
		}
	}
	if ssdpLocation([]byte("NOTIFY * HTTP/1.1\r\n\r\n"), phoneIP) != "" || ssdpLocation(nil, phoneIP) != "" {
		t.Error("not an answer")
	}
}

func TestSSDPAsksPrivateNetworksOnly(t *testing.T) {
	for want, list := range map[bool][][]string{true: {{"192.168.1.10/24", "fe80::1/64"}, {"169.254.3.4/16", "10.0.0.2/8"}},
		false: {{"203.0.113.9/24"}, {"10.0.0.2/8", "203.0.113.9/24"}, {"100.64.0.3/32"}, {"fd12::1/64"}, {}}} {
		for _, texts := range list {
			var addrs []net.Addr
			for _, text := range texts {
				ip, network, _ := net.ParseCIDR(text)
				addrs = append(addrs, &net.IPNet{IP: ip, Mask: network.Mask})
			}
			if privateOnly(addrs) != want {
				t.Errorf("%v asked: %v", texts, !want)
			}
		}
	}
}

const tvDescription = `<?xml version="1.0" encoding="utf-8"?><root xmlns="urn:schemas-upnp-org:device-1-0"><specVersion><major>1</major></specVersion>
<device><deviceType>urn:samsung.com:device:RemoteControlReceiver:1</deviceType><friendlyName>[TV] Samsung &amp; me</friendlyName><modelName>UE55</modelName>
<deviceList><device><friendlyName>inner</friendlyName></device></deviceList></device></root>`

func TestParseDescription(t *testing.T) {
	for name, tc := range map[string]struct{ body, name, model, kind string }{
		"a TV":              {tvDescription, "[TV] Samsung & me", "UE55", wire.KindTV},
		"cut":               {tvDescription[:strings.Index(tvDescription, "<modelName>")], "[TV] Samsung & me", "", wire.KindTV},
		"a document type":   {`<!DOCTYPE r [<!ENTITY x "y">]>` + tvDescription, "", "", ""},
		"an entity":         {strings.Replace(tvDescription, "&amp;", "&x;", 1), "", "", wire.KindTV},
		"a router's button": {strings.Replace(tvDescription, "urn:samsung.com:device:RemoteControlReceiver:1", "urn:schemas-wifialliance-org:device:WFADevice:1", 1), "", "", ""},
		"deep":              {strings.Repeat("<a>", 5000), "", "", ""},
		"not XML":           {"\x00\xff<<<", "", "", ""},
	} {
		got, _ := parseDescription(strings.NewReader(tc.body))
		names, models := append(ranked(got.names), ""), append(ranked(got.models), "")
		if names[0] != tc.name || models[0] != tc.model || got.kind != tc.kind {
			t.Errorf("%s: %q %q %q", name, names, models, got.kind)
		}
	}
}

func TestDescriptionIsReadOnceBoundedAndNeverElsewhere(t *testing.T) {
	elsewhere := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/d.xml", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tvDescription)) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) })
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { elsewhere++ })
	mux.HandleFunc("/endless", func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := w.Write([]byte(strings.Repeat(" ", 1<<16))); err != nil {
				return
			}
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	reader := newDescriptions(t.Context(), homeNet)
	if got, ok := reader.fetch(server.URL + "/d.xml"); !ok || ranked(got.names)[0] != "[TV] Samsung & me" {
		t.Fatalf("read %+v", got)
	}
	if _, ok := reader.fetch(server.URL + "/moved"); ok || elsewhere != 0 {
		t.Fatal("a redirect was followed")
	}
	if _, ok := reader.fetch(server.URL + "/endless"); ok {
		t.Fatal("an endless description was read")
	}
	// An answer from outside this machine's private networks starts nothing.
	reader.read(netip.MustParseAddr("127.0.0.1"), []byte("HTTP/1.1 200 OK\r\nLOCATION: "+server.URL+"/d.xml\r\n\r\n"))
	if len(reader.asked) != 0 {
		t.Fatal("asked a device of another network")
	}
}

// The whole of it: which name wins, who is asked and how often, and that a name stays with its device.
func TestNamerNamesDevicesAndRemembers(t *testing.T) {
	const tv, phone, plug, gateway = "3c:5a:b4:00:00:02", "da:a1:19:00:00:03", "3c:5a:b4:00:00:04", "b8:27:eb:00:00:01"
	at := func(last string) netip.Addr { return netip.MustParseAddr("192.168.1." + last) }
	items := func(pairs ...string) (out []wire.Neighbor) {
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, wire.Neighbor{IP: at(pairs[i]).String(), MAC: pairs[i+1], Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: time.Now()})
		}
		return out
	}
	n := quietNamer()
	var asked []netip.Addr
	router := map[netip.Addr]string{at("3"): "Pixel-7"}
	n.gateways = func() ([]netip.Addr, error) { return []netip.Addr{routerIP, netip.MustParseAddr("203.0.113.1")}, nil }
	n.dns = func(_ context.Context, server netip.Addr, targets []netip.Addr) (map[netip.Addr]string, map[netip.Addr]bool) {
		if server != routerIP {
			t.Errorf("asked %s", server)
		}
		asked = append(asked, targets...)
		all := map[netip.Addr]bool{}
		for _, ip := range targets {
			all[ip] = true
		}
		return router, all
	}
	cast := &mdnsHint{}
	cast.name(nameHost, "android-tv")
	upnp := facts{kind: wire.KindTV}
	upnp.name(nameUPnP, "Living Room TV")
	now := time.Now()
	found := items("1", gateway, "2", tv, "3", phone, "4", plug)
	n.name(t.Context(), found, homeNet, map[netip.Addr]*mdnsHint{at("2"): cast}, map[netip.Addr]facts{at("2"): upnp}, true, now)
	shown := func(items []wire.Neighbor) (out []string) {
		for _, item := range items {
			out = append(out, wire.ShownName(item))
		}
		return out
	}
	maker := makersOf([]net.HardwareAddr{{0x3c, 0x5a, 0xb4, 0, 0, 4}})[plug]
	if got, want := shown(found), []string{"Raspberry Pi router", "Living Room TV", "Pixel-7", maker + " device"}; !slices.Equal(got, want) {
		t.Fatalf("shown %q, want %q", got, want)
	}
	if !slices.Equal(found[1].Names, []string{"Living Room TV", "android-tv"}) || slices.Contains(asked, at("2")) || len(asked) != 3 {
		t.Fatalf("names %q, asked %v (only those without a name)", found[1].Names, asked)
	}
	if _, err := wire.ValidateDiscoveryReport(wire.DiscoveryReport{RequestedAt: now, Items: found}); err != nil {
		t.Fatal(err)
	}
	// A minute later everybody sleeps, the phone has another address and the plug has the phone's: names stay with their
	// device and nobody is asked again.
	asked = nil
	table := []neighbor{}
	for _, item := range items("1", gateway, "2", tv, "3", plug, "5", phone) {
		mac, _ := net.ParseMAC(item.MAC)
		table = append(table, neighbor{netip.MustParseAddr(item.IP), mac})
	}
	if now = now.Add(time.Minute); n.wants(table, homeNet, now) {
		t.Fatal("the network is asked again after a minute")
	}
	found = items("1", gateway, "2", tv, "3", plug, "5", phone)
	n.name(t.Context(), found, homeNet, nil, nil, false, now)
	if got, want := shown(found), []string{"Raspberry Pi router", "Living Room TV", maker + " device", "Pixel-7"}; !slices.Equal(got, want) || len(asked) != 0 {
		t.Fatalf("shown %q, want %q; asked %v", got, want, asked)
	}
	if !n.wants(table, homeNet, now.Add(askUnnamed)) || !n.wants(append(table, neighbor{at("9"), net.HardwareAddr{0x3c, 0x5a, 0xb4, 0, 0, 9}}), homeNet, now) {
		t.Fatal("a device without a name, and a new one, are asked for")
	}
}

// What a hostile device can send to the parsers beside mDNS: they end, and what they return is a name the server takes.
func FuzzNames(f *testing.F) {
	_, question, _ := reverseQuery(7, phoneIP)
	f.Add(netbiosPacket(7, netbiosRow("DESK", 0, 4)))
	f.Add([]byte(tvDescription))
	f.Add([]byte("HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.20/d\r\n\r\n"))
	f.Add([]byte{0, 7, 0x80, 0, 0, 1, 0, 1, 0, 0, 0, 0, 0xc0, 12, 0, 12, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		about, _ := parseDescription(strings.NewReader(string(data)))
		about.name(nameNetBIOS, netbiosName(data, 7))
		if location := ssdpLocation(data, phoneIP); location != "" && !strings.HasPrefix(location, "http://192.168.1.20:") {
			t.Fatalf("leads to %q", location)
		}
		name, _ := reverseAnswer(slices.Clone(data), 7, question)
		about.name(nameRouter, name)
		about.name(nameHost, string(data))
		for _, name := range append(ranked(about.names), ranked(about.models)...) {
			if !wire.NameHint(name) {
				t.Fatalf("name %q", name)
			}
		}
		if len(data) >= 12 { // a message that says it holds more records than it does
			undotLabels(slices.Clone(data))
		}
	})
}
