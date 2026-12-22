// Package exitnode keeps this computer's exit node choice (per OS user) and decides which hosts the one
// PAC + local proxy sends through it: web browsing, apps that use the system proxy, and apps set to the SOCKS5 address.
// While it cannot carry that traffic it is blocked, never sent direct. Other apps are untouched, and no text may claim otherwise.
//
// Prior art: tailscale ipn/prefs.go (ExitNodeID: the choice is the machine's stable ID, not an address)
// and cmd/tailscale/cli/exitnode.go; netbird client/ui/tray_exitnodes.go (one selected exit at a time).
package exitnode

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

// localPrefixes never go through an exit node: they are this computer's own network, and the exit's
// remote dial refuses private targets anyway (CONTRACT.md §4).
var localPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// ::/8 (reserved) holds ::, ::1, IPv4-compatible, IPv4-mapped and NAT64 (64:ff9b::) addresses; those and 6to4
	// can embed a private IPv4. Mapped public IPv4 stays off the exit too: one rule the PAC can match by text.
	netip.MustParsePrefix("::/8"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// localSuffixes are names only this computer's network resolves (RFC 6762 .local, RFC 8375 .home.arpa,
// RFC 6761 .localhost, and the common router names). Single-label names are local too.
var localSuffixes = []string{"localhost", "local", "lan", "home.arpa", "internal"}

// maximumInterfacePrefixes bounds the PAC body.
const maximumInterfacePrefixes = 64

// Excluded reports whether host stays on this computer's network instead of going through the exit node:
// local and private addresses, the user's own interface subnets, local-only names and names under Paperboat's own
// (the local access domain, whose names are its own routes, and the server and console, where people sign in).
func Excluded(host string, interfaces []netip.Prefix, own []string) bool {
	host = strings.TrimPrefix(strings.TrimSuffix(strings.TrimRight(host, "."), "]"), "[")
	if address, err := netip.ParseAddr(host); err == nil {
		address = address.WithZone("")
		for _, prefix := range localPrefixes {
			if prefix.Contains(address) {
				return true
			}
		}
		for _, prefix := range interfaces {
			if prefix.Contains(address) {
				return true
			}
		}
		return false
	}
	host = strings.ToLower(host)
	if host == "" || !strings.Contains(host, ".") || numericLastLabel(host) {
		return true
	}
	for _, suffix := range append(ownNames(own), localSuffixes...) {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// ownNames normalizes Paperboat's own names for matching.
func ownNames(names []string) []string {
	var out []string
	for _, name := range names {
		if name = strings.ToLower(strings.TrimSuffix(name, ".")); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// numericLastLabel catches IPv4 spellings netip refuses but inet_aton accepts (127.1, 0x7f.0.0.1, 0177.0.0.1):
// no top-level domain is numeric, so such a host is an address the exit would resolve to its own network.
func numericLastLabel(host string) bool {
	label := host[strings.LastIndexByte(host, '.')+1:]
	if strings.HasPrefix(label, "0x") {
		return true
	}
	return label != "" && strings.Trim(label, "0123456789") == ""
}

// pacRules is the JavaScript the one PAC places after Paperboat's own routes while an exit node is
// selected (lanroute.ExitRule.PAC): excluded hosts return DIRECT, every other host returns the
// PAC's proxy variable with no DIRECT fallback, so a failing exit never silently becomes direct.
// The rules never resolve a name (isInNet runs only on IPv4 literals).
func pacRules(interfaces []netip.Prefix, own []string) string {
	quote := func(value string) string { encoded, _ := json.Marshal(value); return string(encoded) }
	var b strings.Builder
	b.WriteString("  var exitHost = host.toLowerCase().replace(/\\.+$/, '').replace(/^\\[|\\]$/g, '');\n")
	// Canonical dotted decimal only: other spellings (0177.0.0.1) are names to the rules below, as to Excluded.
	b.WriteString("  if (/^(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])(\\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])){3}$/.test(exitHost)) {\n")
	for _, prefix := range append(append([]netip.Prefix(nil), localPrefixes...), boundedPrefixes(interfaces)...) {
		if !prefix.Addr().Is4() {
			continue
		}
		mask := net.CIDRMask(prefix.Bits(), 32)
		fmt.Fprintf(&b, "    if (isInNet(exitHost, %s, %s)) return 'DIRECT';\n", quote(prefix.Masked().Addr().String()), quote(net.IP(mask).String()))
	}
	b.WriteString("  } else if (exitHost.indexOf(':') >= 0) {\n")
	b.WriteString("    exitHost = exitHost.replace(/%.*$/, '');\n")
	// Standard PAC has no IPv6 prefix test: the fixed local ranges are matched by text, interface subnets
	// with isInNetEx where the browser has it (Chrome, Edge).
	// The first group of ::/8 is 0-ff: "::", or one to two hex digits after leading zeros.
	b.WriteString("    if (/^(::|[0-9a-f]{1,2}:|0[0-9a-f]{2}:|00[0-9a-f]{2}:)/.test(exitHost) || /^2002:/.test(exitHost) || /^f[cd][0-9a-f]{2}:/.test(exitHost) || /^fe[89ab][0-9a-f]:/.test(exitHost) || /^ff[0-9a-f]{2}:/.test(exitHost)) return 'DIRECT';\n")
	for _, prefix := range boundedPrefixes(interfaces) {
		if prefix.Addr().Is6() {
			fmt.Fprintf(&b, "    if (typeof isInNetEx === 'function' && isInNetEx(exitHost, %s)) return 'DIRECT';\n", quote(prefix.Masked().String()))
		}
	}
	b.WriteString("  } else {\n")
	b.WriteString("    if (isPlainHostName(exitHost) || /(^|\\.)(0x[0-9a-f]*|[0-9]+)$/.test(exitHost)) return 'DIRECT';\n")
	for _, suffix := range append(ownNames(own), localSuffixes...) {
		fmt.Fprintf(&b, "    if (exitHost === %s || dnsDomainIs(exitHost, %s)) return 'DIRECT';\n", quote(suffix), quote("."+suffix))
	}
	b.WriteString("  }\n")
	b.WriteString("  return proxy;\n")
	return b.String()
}

func boundedPrefixes(prefixes []netip.Prefix) []netip.Prefix {
	if len(prefixes) > maximumInterfacePrefixes {
		return prefixes[:maximumInterfacePrefixes]
	}
	return prefixes
}
