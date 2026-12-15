// Package lanaddr is the one list of addresses a published LAN service or an exit node never dials (CONTRACT §4):
// the server checks grant targets with it, and the publishing machine checks every address it resolves before it
// dials. Callers check names themselves; this package answers for one address.
package lanaddr

import "net/netip"

type prefix struct {
	reason string
	p      netip.Prefix
}

// Checked before the netip classes, so a metadata address is named as such rather than as link-local. The IPv6 forms
// that carry an IPv4 address a gateway may translate (NAT64, 6to4, IPv4-compatible) are refused whole: a blocked IPv4
// address could hide inside one.
var blocked = []prefix{
	{"metadata", netip.MustParsePrefix("169.254.169.254/32")}, {"metadata", netip.MustParsePrefix("fd00:ec2::254/128")},
	{"metadata", netip.MustParsePrefix("100.100.100.200/32")},
	{"this_network", netip.MustParsePrefix("0.0.0.0/8")}, {"broadcast", netip.MustParsePrefix("255.255.255.255/32")},
	{"translated", netip.MustParsePrefix("64:ff9b::/96")}, {"translated", netip.MustParsePrefix("64:ff9b:1::/48")},
	{"translated", netip.MustParsePrefix("2002::/16")}, {"translated", netip.MustParsePrefix("::/96")},
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Blocked reports whether a LAN service may never reach ip, and why: loopback, link_local, metadata, unspecified,
// multicast, broadcast, this_network, translated or invalid. An IPv4-mapped IPv6 address is judged as its IPv4 address.
func Blocked(ip netip.Addr) (reason string, blocked bool) {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return "invalid", true
	}
	for _, b := range blockedPrefixes() {
		if b.p.Contains(ip) {
			return b.reason, true
		}
	}
	switch {
	case ip.IsUnspecified():
		return "unspecified", true
	case ip.IsLoopback():
		return "loopback", true
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return "link_local", true
	case ip.IsMulticast():
		return "multicast", true
	}
	return "", false
}

// PublicOnly is Blocked for an exit node, which is for the internet: it also refuses private addresses (RFC 1918,
// fc00::/7 and CGNAT 100.64.0.0/10), reason private.
func PublicOnly(ip netip.Addr) (reason string, blocked bool) {
	if reason, blocked := Blocked(ip); blocked {
		return reason, true
	}
	if ip = ip.Unmap(); ip.IsPrivate() || cgnat.Contains(ip) {
		return "private", true
	}
	return "", false
}

func blockedPrefixes() []prefix { return blocked }
