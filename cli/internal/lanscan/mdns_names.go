package lanscan

import (
	"encoding/binary"
	"maps"
	"net/netip"
	"slices"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"golang.org/x/net/dns/dnsmessage"
)

// namedInstances are the types whose instance is what the device is called, those a person names first. The instances of
// others are ids (_googlecast, _matter, _spotify-connect) or name a program (_http).
var namedInstances = []string{"_androidtvremote2._tcp", "_airplay._tcp", "_raop._tcp", "_companion-link._tcp", "_sonos._tcp", "_device-info._tcp", "_smb._tcp",
	"_afpovertcp._tcp", "_workstation._tcp", "_ssh._tcp", "_sftp-ssh._tcp", "_rfb._tcp", "_ipp._tcp", "_ipps._tcp", "_printer._tcp", "_pdl-datastream._tcp",
	"_hap._tcp", "_hap._udp", "_hue._tcp", "_esphomelib._tcp"}

var mdnsKinds = map[string]string{"_androidtvremote2._tcp": wire.KindTV, "_sonos._tcp": wire.KindSpeaker, "_ipp._tcp": wire.KindPrinter, "_ipps._tcp": wire.KindPrinter,
	"_printer._tcp": wire.KindPrinter, "_pdl-datastream._tcp": wire.KindPrinter}

// instance is the announced service of that name, nil when it is none or too many are kept.
func (a *mdnsAnswers) instance(name string, source netip.Addr) *mdnsInstance {
	key := strings.ToLower(name)
	if known := a.instances[key]; known != nil {
		return known
	}
	if _, ok := serviceType(key); !ok || a.pairs >= maxRecords {
		return nil
	}
	a.pairs++
	a.instances[key] = &mdnsInstance{name: name, source: source}
	return a.instances[key]
}

// kind keeps a service type the network has, "_ssh._tcp.local.".
func (a *mdnsAnswers) kind(name string) {
	kind := strings.TrimSuffix(name, ".local.")
	if wire.MDNSHint(wire.MDNSService{Type: kind, Port: 1}) && !a.types[kind] && a.pairs < maxRecords {
		a.types[kind] = true
		a.pairs++
	}
}

// moreTypes are the types heard of that were not asked for.
func (a *mdnsAnswers) moreTypes() []string {
	types := slices.DeleteFunc(slices.Sorted(maps.Keys(a.types)), func(kind string) bool {
		return slices.Contains(mdnsTypes, kind) || slices.Contains(mdnsNameTypes, kind)
	})
	return types[:min(len(types), mdnsMoreTypes)]
}

// hints joins the records per IP: each host name names its addresses; each instance adds its service, name and TXT to
// its host's addresses, or to the responder when no address record came.
func (a *mdnsAnswers) hints() map[netip.Addr]*mdnsHint {
	out := map[netip.Addr]*mdnsHint{}
	hint := func(addr netip.Addr) *mdnsHint {
		if out[addr] == nil {
			out[addr] = &mdnsHint{}
		}
		return out[addr]
	}
	for name, addrs := range a.hosts {
		for _, addr := range addrs {
			addHost(hint(addr), name, addr)
		}
	}
	repeats := a.repeaters()
	for _, key := range slices.Sorted(maps.Keys(a.instances)) {
		instance := a.instances[key]
		kind, _ := serviceType(key)
		addrs := a.hosts[instance.host]
		if len(addrs) == 0 {
			if repeats[instance.source] {
				continue
			}
			addrs = []netip.Addr{instance.source}
		}
		for _, addr := range addrs {
			h := hint(addr)
			if instance.host != "" {
				addHost(h, instance.host, addr)
			}
			h.describe(kind, instance)
			service := wire.MDNSService{Type: kind, Port: instance.port}
			if len(h.services) < wire.MaxMDNSServices && wire.MDNSHint(service) && !slices.Contains(h.services, service) {
				h.services = append(h.services, service)
			}
		}
	}
	return out
}

// repeaters are the responders that answer for other hosts, as a router between two networks does: a record without an
// address from one of them says nothing about the responder.
func (a *mdnsAnswers) repeaters() map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	for _, instance := range a.instances {
		if addrs := a.hosts[instance.host]; len(addrs) > 0 && instance.source.Is4() &&
			slices.ContainsFunc(addrs, netip.Addr.Is4) && !slices.Contains(addrs, instance.source) {
			out[instance.source] = true
		}
	}
	return out
}

// describe takes the name, model and kind an instance tells.
func (h *mdnsHint) describe(kind string, instance *mdnsInstance) {
	place := slices.Index(namedInstances, kind)
	if place < 0 {
		place = len(namedInstances)
	} else if name := instanceName(instance.name); mdnsKinds[kind] != wire.KindPrinter || !strings.Contains(name, " @ ") { // a printer its computer shares
		h.name(nameInstance+nameRank(place), name)
	}
	for _, pair := range instance.txt[:min(len(instance.txt), 64)] {
		key, value, _ := strings.Cut(pair, "=")
		switch key := strings.ToLower(key); {
		case key == "fn" && kind == "_googlecast._tcp", key == "friendly_name":
			h.name(nameTXT, value)
		case key == "md" || key == "model" || key == "ty":
			h.model(nameInstance+nameRank(place), value)
		}
	}
	if h.kind == "" {
		h.kind = mdnsKinds[kind]
	}
}

// instanceName is the readable part of an instance's first label: "AABBCCDDEEFF@Kitchen" (_raop) and
// "RINCON_...@Kitchen" (_sonos) are Kitchen.
func instanceName(instance string) string {
	labels := strings.Split(strings.TrimSuffix(instance, "."), ".")
	name := strings.Join(labels[:max(len(labels)-3, 0)], ".")
	if id, rest, ok := strings.Cut(name, "@"); ok && rest != "" && !strings.HasSuffix(id, " ") {
		name = rest
	}
	return dotted(name)
}

func addHost(h *mdnsHint, name string, addr netip.Addr) {
	if name = hostLabel(name); !madeUp(name, addr) {
		h.name(nameHost, name)
	}
}

// hostLabel turns "nas.local." into "nas" (a hint; .local names are never resolved by Paperboat).
func hostLabel(name string) string {
	return dotted(strings.TrimSuffix(strings.TrimSuffix(name, "."), ".local"))
}

// serviceType returns "_ssh._tcp" for an instance name "my nas._ssh._tcp.local.".
func serviceType(instance string) (string, bool) {
	labels := strings.Split(strings.TrimSuffix(instance, "."), ".")
	last := len(labels) - 1
	if last < 3 || labels[last] != "local" || labels[last-1] != "_tcp" && labels[last-1] != "_udp" || !strings.HasPrefix(labels[last-2], "_") {
		return "", false
	}
	return labels[last-2] + "." + labels[last-1], true
}

// undotted stands for a dot inside a label ("Dr. Who's TV"), which dnsmessage refuses together with the whole packet.
const undotted = '\x1f'

func dotted(label string) string { return strings.ReplaceAll(label, string(rune(undotted)), ".") }

// undotLabels replaces the dots inside the labels of a DNS message, in place. A broken message is left to the parser.
func undotLabels(message []byte) {
	const header = 12
	if len(message) < header {
		return
	}
	name := func(at int) int {
		for at < len(message) {
			length := int(message[at])
			if at++; length == 0 {
				return at
			}
			if length >= 64 { // a pointer, two bytes
				return at + 1
			}
			for i := at; i < min(at+length, len(message)); i++ {
				if message[i] == '.' {
					message[i] = undotted
				}
			}
			at += length
		}
		return at
	}
	count := func(at int) int { return int(binary.BigEndian.Uint16(message[at:])) }
	at := header
	for i := 0; i < count(4) && at < len(message); i++ {
		at = name(at) + 4
	}
	for i := 0; i < count(6)+count(8)+count(10) && at < len(message); i++ {
		if at = name(at); at+10 > len(message) {
			return
		}
		kind, length := dnsmessage.Type(count(at)), count(at+8)
		at += 10
		switch {
		case kind == dnsmessage.TypePTR:
			name(at)
		case kind == dnsmessage.TypeSRV && length > 6:
			name(at + 6)
		}
		at += length
	}
}
