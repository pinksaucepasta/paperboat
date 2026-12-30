// Package lanaddr is the one list of addresses a published LAN service or an exit node never dials (CONTRACT §4):
// the server checks grant targets with it, and the publishing machine checks every address it resolves before it
// dials. Callers check names themselves; this package answers for one address.
package lanaddr

import (
	"net/netip"
	"slices"
)

type prefix struct {
	reason string
	p      netip.Prefix
}

// Checked before link-local, so a metadata address is named as such rather than as link-local.
var blocked = []prefix{
	{"metadata", netip.MustParsePrefix("169.254.169.254/32")}, {"metadata", netip.MustParsePrefix("fd00:ec2::/48")}, // AWS
	{"metadata", netip.MustParsePrefix("100.100.100.200/32")}, {"metadata", netip.MustParsePrefix("168.63.129.16/32")}, // Alibaba, Azure WireServer
	// GCP, Oracle, Scaleway, Linode: whole prefixes, as tailscale net/routelimits/routelimits.go lists them.
	{"metadata", netip.MustParsePrefix("fd20:ce::/48")}, {"metadata", netip.MustParsePrefix("fd00:c1::/48")},
	{"metadata", netip.MustParsePrefix("fd00:42::/48")}, {"metadata", netip.MustParsePrefix("fd00:a9fe:a9fe::/48")},
	{"this_network", netip.MustParsePrefix("0.0.0.0/8")}, {"broadcast", netip.MustParsePrefix("255.255.255.255/32")},
	{"reserved", netip.MustParsePrefix("240.0.0.0/4")},
	// Local-use NAT64 (the embedded IPv4 position varies) and the unspecified, loopback and IPv4-compatible forms.
	{"translated", netip.MustParsePrefix("64:ff9b:1::/48")}, {"translated", netip.MustParsePrefix("::/96")},
}

var (
	cgnat     = netip.MustParsePrefix("100.64.0.0/10")
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
	siteLocal = netip.MustParsePrefix("fec0::/10") // deprecated (RFC 3879); netip does not call it private
)

// Reached returns the IPv4 address an IPv4-mapped, NAT64 or 6to4 address ends at, else ip: a blocked IPv4 address
// could hide inside one.
func Reached(ip netip.Addr) netip.Addr {
	ip = ip.Unmap()
	raw := ip.As16()
	switch {
	case nat64.Contains(ip):
		return netip.AddrFrom4([4]byte(raw[12:]))
	case sixToFour.Contains(ip):
		return netip.AddrFrom4([4]byte(raw[2:6]))
	}
	return ip
}

// Blocked reports whether a LAN service may never reach ip, and why: loopback, link_local, metadata,
// multicast, broadcast, reserved, this_network, translated or invalid. An IPv4-mapped, NAT64 or 6to4 address is judged as
// the IPv4 address it reaches.
func Blocked(ip netip.Addr) (reason string, refused bool) {
	if !ip.IsValid() || ip.Zone() != "" {
		return "invalid", true
	}
	ip = Reached(ip)
	switch {
	case ip.IsLoopback():
		return "loopback", true
	case ip.IsMulticast():
		return "multicast", true
	}
	for _, b := range blocked {
		if b.p.Contains(ip) {
			return b.reason, true
		}
	}
	if ip.IsLinkLocalUnicast() {
		return "link_local", true
	}
	return "", false
}

// pbAddresses are the addresses pb gives other machines and published services on each computer. The same one leads somewhere
// else in another workspace, and through the computer's own access.
var pbAddresses = netip.MustParsePrefix("127.100.0.0/16")

// PB reports an address of pb's own block.
func PB(ip netip.Addr) bool { return pbAddresses.Contains(ip.Unmap()) }

// TunnelBlocked is Blocked for a tunnel's target, which may also be on the machine itself: loopback is allowed, but for pb's
// addresses, which are not this machine.
func TunnelBlocked(ip netip.Addr) bool {
	_, refused := Blocked(ip)
	return refused && !ip.Unmap().IsLoopback() || PB(ip)
}

// BlockedRange reports whether any address of p is one Blocked refuses, so a range holding one is never published.
func BlockedRange(p netip.Prefix) bool {
	if _, refused := Blocked(p.Addr()); refused {
		return true
	}
	return slices.ContainsFunc(append([]prefix{
		{p: netip.MustParsePrefix("127.0.0.0/8")}, {p: netip.MustParsePrefix("169.254.0.0/16")}, {p: netip.MustParsePrefix("224.0.0.0/4")},
		{p: netip.MustParsePrefix("fe80::/10")}, {p: netip.MustParsePrefix("ff00::/8")}, {p: nat64}, {p: sixToFour},
	}, blocked...), func(b prefix) bool { return b.p.Overlaps(p) })
}

// PublicOnly is Blocked for an exit node, which is for the internet: it also refuses private addresses (RFC 1918,
// fc00::/7, fec0::/10 and CGNAT 100.64.0.0/10), reason private. The server also holds every address a customer
// gives it to this.
func PublicOnly(ip netip.Addr) (reason string, blocked bool) {
	if reason, blocked := Blocked(ip); blocked {
		return reason, true
	}
	if ip = Reached(ip); ip.IsPrivate() || cgnat.Contains(ip) || siteLocal.Contains(ip) {
		return "private", true
	}
	return "", false
}

// Covers reports whether ip is target (an IP address) or inside it (a CIDR); a DNS name covers nothing.
func Covers(target string, ip netip.Addr) bool {
	ip = Reached(ip)
	if want, err := netip.ParseAddr(target); err == nil {
		return Reached(want) == ip
	}
	prefix, err := netip.ParsePrefix(target)
	return err == nil && prefix.Contains(ip)
}
