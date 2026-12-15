package nativeprivate

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

// The LAN kinds make the remote machine dial a host on its own network (a published LAN service) or, for an exit
// node, on the internet. Unlike the other kinds their target is never the machine's loopback.
const (
	KindLANService = "machine_lan_service"
	KindExit       = "machine_exit"
)

// LAN reports whether kind dials off the machine (machine_lan_service or machine_exit).
func LAN(kind string) bool { return kind == KindLANService || kind == KindExit }

// Fenced reports whether kind carries the actor, installation, boot, policy and announcement fences.
func Fenced(kind string) bool { return kind == "machine_service" || LAN(kind) }

var (
	// Cloud metadata services: AWS/GCP/Azure/OCI (169.254.169.254, also link-local), AWS IPv6, Alibaba, Azure
	// WireServer.
	metadataAddrs = []netip.Addr{netip.MustParseAddr("169.254.169.254"), netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("100.100.100.200"), netip.MustParseAddr("168.63.129.16")}
	refusedRanges = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),      // "this network": Linux connects 0.0.0.0 to itself
		netip.MustParsePrefix("240.0.0.0/4"),    // reserved, includes the limited broadcast 255.255.255.255
		netip.MustParsePrefix("::/96"),          // unspecified, loopback and IPv4-compatible forms
		netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64: the embedded IPv4 position varies
	}
	privateRanges = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")} // CGNAT; RFC 1918 and fc00::/7 are IsPrivate
	nat64         = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour     = netip.MustParsePrefix("2002::/16")
)

// embedded returns the IPv4 address an IPv4-mapped, NAT64 (64:ff9b::/96) or 6to4 (2002::/16) address reaches,
// else addr.
func embedded(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	raw := addr.As16()
	switch {
	case addr.Is6() && nat64.Contains(addr):
		return netip.AddrFrom4([4]byte(raw[12:]))
	case addr.Is6() && sixToFour.Contains(addr):
		return netip.AddrFrom4([4]byte(raw[2:6]))
	}
	return addr
}

// RefusedLANAddress reports an address a LAN or exit flow must never reach from the remote machine: loopback,
// link-local (169.254/16, fe80::/10), cloud metadata, unspecified, multicast and broadcast, scoped (zoned)
// addresses, and those forms hidden in an IPv4-mapped or NAT64 address. The machine's own interface addresses
// are refused separately by the dialer, which knows them.
func RefusedLANAddress(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = embedded(addr)
	if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() || slices.Contains(metadataAddrs, addr) {
		return true
	}
	for _, prefix := range refusedRanges {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// PrivateAddress reports RFC 1918, 100.64/10 and fc00::/7 addresses: an exit node never dials them.
func PrivateAddress(addr netip.Addr) bool {
	addr = embedded(addr)
	return addr.IsPrivate() || slices.ContainsFunc(privateRanges, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// HostName reports a DNS name a LAN binding may carry: at least two labels of [a-z0-9-] (≤63 each, ≤253 total),
// a non-numeric last label, and never .local or .lan (mDNS and home-router names are hints, never resolved by us).
func HostName(host string) bool {
	host = strings.ToLower(host)
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// lanTarget checks a LAN binding's "host:port" syntactically: a canonical port and either a canonical IP literal
// that is not refused or a host name. Resolution and the full checks run on the remote machine before it dials.
func lanTarget(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || !canonicalPort(port) {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String() == host && !RefusedLANAddress(addr)
	}
	return HostName(host)
}
