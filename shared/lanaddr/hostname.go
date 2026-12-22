package lanaddr

import (
	"net/netip"
	"strings"
)

// HostLabels spells a LAN host's address as the labels above its machine's name: 192.168.1.50 as itself, an IPv6
// address as one label of eight dashed groups (fd00-0000-…-0050).
func HostLabels(ip netip.Addr) string {
	if ip = ip.Unmap(); ip.Is4() {
		return ip.String()
	}
	return strings.ReplaceAll(ip.StringExpanded(), ":", "-")
}

// CutHostLabels splits a name that starts with HostLabels: the address, and the name below it.
func CutHostLabels(name string) (ip netip.Addr, rest string, ok bool) {
	if labels := strings.SplitN(name, ".", 5); len(labels) == 5 {
		if ip, err := netip.ParseAddr(strings.Join(labels[:4], ".")); err == nil {
			return ip, labels[4], true
		}
	}
	label, rest, found := strings.Cut(name, ".")
	ip, err := netip.ParseAddr(strings.ReplaceAll(label, "-", ":"))
	if !found || err != nil || HostLabels(ip) != label {
		return netip.Addr{}, "", false
	}
	return ip, rest, true
}
