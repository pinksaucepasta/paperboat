package lanscan

import (
	"context"
	"encoding/hex"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// lookupBudget is what asking the router and the devices themselves for names may add to a scan.
	lookupBudget = 1500 * time.Millisecond
	// A device without a name is asked again after askUnnamed, one with a name after askNamed.
	askUnnamed = 15 * time.Minute
	askNamed   = 24 * time.Hour
)

// nameRank orders the places a name comes from, the best first: what a person called the device, then its host name.
type nameRank int

const (
	nameTXT      nameRank = 0   // mDNS TXT fn (Cast) and friendly_name (ESPHome)
	nameUPnP     nameRank = 1   // friendlyName
	nameInstance nameRank = 10  // + the place of its type in namedInstances
	nameHost     nameRank = 100 // mDNS
	nameRouter   nameRank = 101
	nameNetBIOS  nameRank = 102
)

// facts are what is known of one device, one name and one model per place.
type facts struct {
	names, models map[nameRank]string
	kind          string
}

func (f *facts) name(rank nameRank, text string) {
	if text = readable(text); text != "" {
		keep(&f.names, rank, text)
	}
}

func (f *facts) model(rank nameRank, text string) {
	if text = readable(appleModel.ReplaceAllString(text, "")); text != "" {
		keep(&f.models, rank, text)
	}
}

// keep takes the alphabetically first of several, so the order of the answers changes nothing.
func keep(to *map[nameRank]string, rank nameRank, text string) {
	if *to == nil {
		*to = map[nameRank]string{}
	}
	if old, ok := (*to)[rank]; !ok || text < old {
		(*to)[rank] = text
	}
}

// add takes in newer facts: each place's name replaces the one it gave before.
func (f *facts) add(newer facts) {
	for _, each := range []struct{ to, from *map[nameRank]string }{{&f.names, &newer.names}, {&f.models, &newer.models}} {
		for rank, text := range *each.from {
			if *each.to == nil {
				*each.to = map[nameRank]string{}
			}
			(*each.to)[rank] = text
		}
	}
	if newer.kind != "" {
		f.kind = newer.kind
	}
}

// ranked lists texts, the best first, each once.
func ranked(texts map[nameRank]string) []string {
	ranks := make([]nameRank, 0, len(texts))
	for rank := range texts {
		ranks = append(ranks, rank)
	}
	slices.Sort(ranks)
	out := []string{}
	for _, rank := range ranks {
		if len(out) < MaxNames && !slices.ContainsFunc(out, func(have string) bool { return strings.EqualFold(have, texts[rank]) }) {
			out = append(out, texts[rank])
		}
	}
	return out
}

var (
	appleModel = lazyre.New(`\d+,\d+$`) // AppleTV11,1
	// deviceID is a part of a name that is a number for machines: a UUID, a MAC, 12 or more hex digits, or an IPv4 address.
	deviceID = lazyre.New(`(?i)(^|[-_ .:@(\[]+)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|([0-9a-f]{2}[:-]){5}[0-9a-f]{2}|` +
		`[0-9a-f]{12,}|\d{1,3}(\.\d{1,3}){3}(:\d+)?)($|[-_ .:@)\]]+)`)
	shortID = lazyre.New(`(?i)^[0-9a-f]*[0-9][0-9a-f]*$`)
	numbers = lazyre.New(`\d+`)
)

// noNames are what many devices call themselves when nobody named them.
var noNames = map[string]bool{"localhost": true, "unknown": true, "android": true, "uuid": true, "rincon": true, "none": true, "null": true,
	"device": true, "host": true, "default": true, "espressif": true, "gateway": true, "router": true, "wps": true, "linux": true, "wfadevice": true}

// readable is the part of a device's own name a person would recognise, or "".
func readable(text string) string {
	text = deviceID.ReplaceAllString(wire.TidyName(text), " - ")
	var parts []string
	for part := range strings.SplitSeq(text, " - ") {
		part = strings.Trim(part, " -_.:@")
		bare := strings.NewReplacer("-", "", "_", "", " ", "").Replace(part)
		if !strings.ContainsFunc(part, unicode.IsLetter) || noNames[strings.ToLower(strings.Trim(part, "()"))] || len(bare) >= 6 && shortID.MatchString(bare) {
			continue
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " - ")
}

// madeUp reports a host name made from the address, as routers and providers answer for a device they do not know:
// ip-192-168-1-5, 5.1.168.192.example, c0a80105 or dhcp-5.
func madeUp(name string, ip netip.Addr) bool {
	if !ip.Is4() {
		return false
	}
	raw := ip.As4()
	octets := []int{int(raw[0]), int(raw[1]), int(raw[2]), int(raw[3])}
	var in []int
	for _, digits := range numbers.FindAllString(name, 16) {
		n, _ := strconv.Atoi(digits)
		in = append(in, n)
	}
	for start := 0; start+4 <= len(in); start++ {
		four := slices.Clone(in[start : start+4])
		if slices.Equal(four, octets) {
			return true
		}
		if slices.Reverse(four); slices.Equal(four, octets) {
			return true
		}
	}
	name = strings.ToLower(name)
	if strings.Contains(name, hex.EncodeToString(raw[:])) {
		return true
	}
	word := strings.Trim(numbers.ReplaceAllString(name, ""), "-_. ")
	return len(in) == 1 && in[0] == octets[3] && slices.Contains([]string{"dhcp", "host", "client", "ip", "pc", "user", "unknown", "device", "lan"}, word)
}

// remembered is what earlier scans learned of one device, so a sleeping one keeps its name and nobody is asked twice.
type remembered struct {
	facts
	maker     string
	makerRead bool
	heard     bool // the whole network was asked for names since this device is known
	asked     time.Time
	seen      time.Time
}

func (r *remembered) stale(now time.Time) bool {
	if len(r.names) > 0 {
		return now.Sub(r.asked) >= askNamed
	}
	return now.Sub(r.asked) >= askUnnamed
}

// namer finds the names, models, kinds and makers of the devices a scan found.
type namer struct {
	mu    sync.Mutex
	known map[string]*remembered // by wire.DeviceKeys
	// network is the routers' cards: behind others are other devices.
	network string

	gateways func() ([]netip.Addr, error)
	ssdp     func(ctx context.Context, own []netip.Prefix) map[netip.Addr]facts
	dns      func(ctx context.Context, server netip.Addr, targets []netip.Addr) (names map[netip.Addr]string, asked map[netip.Addr]bool)
	netbios  func(ctx context.Context, targets []netip.Addr) map[netip.Addr]string
}

var devices = &namer{known: map[string]*remembered{}, gateways: defaultGateways, ssdp: querySSDP, dns: askRouter, netbios: queryNetBIOS}

// wants reports whether this scan should ask the whole network for names: a device is new, or was not asked for long.
func (d *namer) wants(table []neighbor, own []netip.Prefix, now time.Time) bool {
	items := merge(table, nil, own, now)
	if len(items) == 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enter(table)
	return slices.ContainsFunc(wire.DeviceKeys(items), func(key string) bool {
		device := d.known[key]
		return key != "" && (device == nil || !device.heard || device.stale(now))
	})
}

// enter forgets every device when the routers are others than in the scan before. A table without them says nothing.
func (d *namer) enter(table []neighbor) {
	gateways, _ := d.gateways()
	var cards []string
	for _, row := range table {
		if slices.Contains(gateways, row.ip.Unmap()) {
			cards = append(cards, row.mac.String())
		}
	}
	slices.Sort(cards)
	network := strings.Join(slices.Compact(cards), ",")
	if network == "" || network == d.network {
		return
	}
	if d.network != "" {
		clear(d.known)
	}
	d.network = network
}

// name fills in what the devices are called. heard is what the whole network answered; whole tells it was asked.
func (d *namer) name(ctx context.Context, items []wire.Neighbor, own []netip.Prefix, hints map[netip.Addr]*mdnsHint, upnp map[netip.Addr]facts, whole bool, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	keys, device := wire.DeviceKeys(items), make([]*remembered, len(items))
	ips := make([]netip.Addr, len(items))
	for i, key := range keys {
		ips[i] = netip.MustParseAddr(items[i].IP)
		if device[i] = d.known[key]; device[i] == nil {
			device[i] = &remembered{}
			if key != "" {
				d.known[key] = device[i]
			}
		}
		if hint := hints[ips[i]]; hint != nil {
			device[i].add(hint.facts)
		}
		if found, ok := upnp[ips[i]]; ok {
			device[i].add(found)
			items[i].Sources = append(items[i].Sources, "ssdp")
		}
		device[i].seen = now
		device[i].heard = device[i].heard || whole
	}
	gateways, _ := d.gateways() // none known: nobody is asked, and the router is an ordinary device
	d.look(ctx, items, ips, device, own, gateways, whole, now)
	readMakers(items, device)
	for i := range items {
		items[i].Names, items[i].Kind, items[i].Vendor = ranked(device[i].names), device[i].kind, device[i].maker
		if slices.Contains(gateways, ips[i]) {
			items[i].Kind = wire.KindRouter
		}
		if models := ranked(device[i].models); len(models) > 0 {
			items[i].Model = models[0]
		}
	}
	d.forget(now)
}

// look asks the router, and the devices themselves, about those still without a name.
func (d *namer) look(ctx context.Context, items []wire.Neighbor, ips []netip.Addr, device []*remembered, own []netip.Prefix, gateways []netip.Addr, whole bool, now time.Time) {
	at := map[netip.Addr]int{}
	var unnamed []netip.Addr
	for i, ip := range ips {
		named, reachable := len(device[i].names) > 0, ip.Is4() && nearby(ip, own)
		if !named && reachable && device[i].stale(now) {
			at[ip] = i
			unnamed = append(unnamed, ip)
		} else if whole && (named || !reachable) {
			device[i].asked = now
		}
	}
	if len(unnamed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	var bios map[netip.Addr]string
	var wg sync.WaitGroup
	wg.Go(func() {
		defer safego.Report()
		bios = d.netbios(ctx, unnamed)
	})
	for _, ip := range unnamed {
		device[at[ip]].asked = now // unless the router did not get to it
	}
	for server, targets := range byGateway(unnamed, own, gateways) {
		names, asked := d.dns(ctx, server, targets)
		for _, ip := range targets {
			i := at[ip]
			if !asked[ip] {
				device[i].asked = time.Time{}
			}
			if name := names[ip]; name != "" && !madeUp(name, ip) {
				device[i].name(nameRouter, name)
				items[i].Sources = append(items[i].Sources, "dns")
			}
		}
	}
	wg.Wait()
	for ip, name := range bios {
		if i, ours := at[ip]; ours && !madeUp(name, ip) {
			device[i].name(nameNetBIOS, name)
			items[i].Sources = append(items[i].Sources, "netbios")
		}
	}
}

// byGateway sorts targets by the default gateway of the network they are in; a network without one has nobody to ask.
func byGateway(targets []netip.Addr, own []netip.Prefix, gateways []netip.Addr) map[netip.Addr][]netip.Addr {
	out := map[netip.Addr][]netip.Addr{}
	for _, ip := range targets {
		for _, gateway := range gateways {
			if nearby(gateway, own) && slices.ContainsFunc(own, func(p netip.Prefix) bool { return p.Contains(ip) && p.Contains(gateway) }) {
				out[gateway] = append(out[gateway], ip)
				break
			}
		}
	}
	return out
}

// nearby reports a private address of another host on this machine's own networks: the only ones asked anything.
func nearby(ip netip.Addr, own []netip.Prefix) bool {
	return ip.IsPrivate() && !refused(ip) && !ownAddress(ip, own) && onOwnSubnet(ip, own)
}

// readMakers looks up the makers of devices seen for the first time.
func readMakers(items []wire.Neighbor, device []*remembered) {
	var unread []net.HardwareAddr
	for i, n := range items {
		if mac, err := net.ParseMAC(n.MAC); err == nil && !device[i].makerRead {
			unread = append(unread, mac)
		}
	}
	makers := makersOf(unread)
	for i, n := range items {
		if !device[i].makerRead {
			device[i].maker, device[i].makerRead = makers[n.MAC], n.MAC != ""
		}
	}
}

// forget bounds what is remembered: those seen longest ago go first.
func (d *namer) forget(now time.Time) {
	for age := 30 * 24 * time.Hour; len(d.known) > 4*MaxItems; age /= 2 {
		for key, device := range d.known {
			if now.Sub(device.seen) >= age {
				delete(d.known, key)
			}
		}
	}
}
