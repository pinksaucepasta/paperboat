package machineservices

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"unicode"
)

// Kinds of a neighbour, told by what it announces or by being the network's default gateway.
const (
	KindRouter  = "router"
	KindPrinter = "printer"
	KindTV      = "tv"
	KindSpeaker = "speaker"
)

var kindWords = map[string]string{KindRouter: "router", KindPrinter: "printer", KindTV: "TV", KindSpeaker: "speaker"}

// maxShownName bounds a name a device gave itself, in characters.
const maxShownName = 64

// ShownName is what a neighbour is called everywhere (console, pb, the app): the best name it has (Names are in that
// order), else its model, else Described.
func ShownName(n Neighbor) string {
	if name := KnownName(n); name != "" {
		return name
	}
	return Described(n)
}

// KnownName is the name or model a neighbour gave itself, or "".
func KnownName(n Neighbor) string {
	if len(n.Names) > 0 {
		return n.Names[0]
	}
	return n.Model
}

// Described is what a neighbour without a name is called: by its maker and kind.
func Described(n Neighbor) string {
	kind := kindWords[n.Kind]
	switch {
	case n.Vendor != "" && kind != "":
		return n.Vendor + " " + kind
	case n.Vendor != "":
		return n.Vendor + " device"
	case kind != "":
		return strings.ToUpper(kind[:1]) + kind[1:]
	case randomisedMAC(n.MAC):
		return "Phone or laptop"
	}
	return "Network device"
}

// randomisedMAC reports a MAC a device made up for itself, as phones and laptops do for each Wi-Fi; not the ones
// containers (02:42) and virtual machines (52:54:00) get.
func randomisedMAC(text string) bool {
	mac, err := net.ParseMAC(text)
	return err == nil && len(mac) == 6 && mac[0]&3 == 2 && !strings.HasPrefix(mac.String(), "02:42:") && !strings.HasPrefix(mac.String(), "52:54:00:")
}

// TidyName makes untrusted text a name: one line of printable characters, bounded; "" when nothing is left.
func TidyName(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return ' '
		case r == unicode.ReplacementChar || !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > maxShownName {
		text = strings.TrimSpace(string(runes[:maxShownName]))
	}
	return text
}

// DeviceKeys tells for each neighbour which device it is, over time: its MAC, with the address when the MAC answers at
// several IPv4 addresses (a router or proxy ARP stands there for others); "" without a MAC.
func DeviceKeys(items []Neighbor) []string {
	at := map[string]int{}
	four := func(n Neighbor) bool {
		ip, err := netip.ParseAddr(n.IP)
		return err == nil && ip.Is4()
	}
	for _, n := range items {
		if four(n) {
			at[n.MAC]++
		}
	}
	keys := make([]string, len(items))
	for i, n := range items {
		if keys[i] = n.MAC; n.MAC != "" && at[n.MAC] > 1 {
			keys[i] += " " + n.IP
		}
	}
	return keys
}

// KeepNames gives each neighbour without a name the one the same device had in an earlier scan.
func KeepNames(items, earlier []Neighbor) {
	named := map[string]Neighbor{}
	for i, key := range DeviceKeys(earlier) {
		if key != "" && KnownName(earlier[i]) != "" {
			named[key] = earlier[i]
		}
	}
	for i, key := range DeviceKeys(items) {
		if old, ok := named[key]; ok && KnownName(items[i]) == "" {
			items[i].Names, items[i].Model = slices.Clone(old.Names), old.Model
		}
	}
}
