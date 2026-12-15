package mint

import (
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Native private grant kinds: a machine's own loopback port (machine_service), a LAN host or range the machine
// publishes (machine_lan_service) and a destination reached through an exit node (machine_exit). All three carry the
// machine's installation, boot, policy and announcement fences.
func nativeFencedKind(kind string) bool {
	return kind == "machine_service" || kind == "machine_lan_service" || kind == "machine_exit"
}

var nativeTargetLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Addresses no LAN or exit target may be, besides loopback, link-local, multicast and unspecified (netip): "this
// network", limited broadcast, the cloud metadata services that are not link-local, and the IPv6 forms that carry an
// IPv4 address a gateway may translate (NAT64, 6to4, IPv4-compatible), so a blocked IPv4 cannot hide inside one.
var nativeBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"), netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("::/96"),
}

// Private ranges an exit node never dials (it is for the internet): RFC 1918 and fc00::/7 (IsPrivate), and CGNAT.
var nativeCGNAT = netip.MustParsePrefix("100.64.0.0/10")

// ValidNativeTarget reports whether address may be the target of a native private grant of kind. A machine service is
// the machine's own loopback port. A LAN service or exit target is host:port with a canonical port, where an IP literal
// is never loopback, link-local (169.254.169.254 included), multicast, unspecified, broadcast or a metadata address (an
// exit target also never private), and a name is lowercase, has at least two labels and is not localhost, .local or
// .lan. Only the shape is checked here: the machine resolves names itself and checks every address before it dials.
func ValidNativeTarget(kind, address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return false
	}
	switch kind {
	case "machine_service":
		return host == "127.0.0.1" || host == "::1"
	case "machine_lan_service", "machine_exit":
	default:
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && !BlockedNativeAddr(ip, kind == "machine_exit")
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 || host == "localhost" {
		return false
	}
	for _, l := range labels {
		if !nativeTargetLabel.MatchString(l) {
			return false
		}
	}
	last := labels[len(labels)-1]
	if _, err := strconv.Atoi(last); err == nil || last == "localhost" || last == "local" || last == "lan" {
		return false
	}
	return true
}

// BlockedNativeAddr reports whether a LAN or exit target address is refused (exit also refuses private addresses).
func BlockedNativeAddr(ip netip.Addr, exit bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range nativeBlockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return exit && (ip.IsPrivate() || nativeCGNAT.Contains(ip))
}
