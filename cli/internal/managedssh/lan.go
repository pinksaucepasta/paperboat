package managedssh

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strings"
)

// SSH to published LAN services (contract §5): `ssh user@<svc>.<machine>.<domain>` reaches a host service and
// `ssh user@<ip>` an address inside a published subnet, both through the machine that published them; the daemon's
// route table (lanroute) picks the route. The LAN host keeps its own host keys in the user's normal known_hosts: pb
// pins nothing and offers no managed certificate.

var (
	// ErrServiceHostInvalid is a host that is not <service>.<machine>.<domain>.
	ErrServiceHostInvalid = errors.New("SSH host is not <service>.<machine>.<domain>")
)

// ParseServiceHost accepts exactly <service>.<machine>.<domain>, two labels beneath the canonical suffix. A numeric
// first label is a raw port name, never a service (contract §0).
func ParseServiceHost(host, domain string) (service, machine string, err error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if ValidateAliasDomain(domain) != nil || !strings.HasSuffix(host, "."+domain) {
		return "", "", ErrServiceHostInvalid
	}
	service, machine, ok := strings.Cut(strings.TrimSuffix(host, "."+domain), ".")
	if !ok || !validAliasLabel(service) || !validAliasLabel(machine) || allDigits(service) {
		return "", "", ErrServiceHostInvalid
	}
	return service, machine, nil
}

func allDigits(value string) bool {
	return strings.Trim(value, "0123456789") == ""
}

func overlapsLocal(prefix netip.Prefix, local []netip.Prefix) bool {
	return slices.ContainsFunc(local, prefix.Overlaps)
}

// LANConnectsDirectly is the fragment's Match exec check: true (OpenSSH connects on its own) unless host is an IP
// literal inside one of prefixes that overlaps none of this computer's networks, or a numeric spelling Go does not
// read (NumericIPv4Spelling). The fragment runs it negated, so any failure to answer (pb missing, a crash) sends the
// connection to pb's proxy, which refuses it with a reason, instead of onto whatever network this computer is on now
// (fails closed).
func LANConnectsDirectly(host string, prefixes, local []netip.Prefix) bool {
	address, err := netip.ParseAddr(host)
	if err != nil {
		return !NumericIPv4Spelling(host)
	}
	if address.Zone() != "" {
		return true
	}
	address = address.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(address) && !overlapsLocal(prefix, local) {
			return false
		}
	}
	return true
}

// NumericIPv4Spelling reports a host the system resolver reads as an IPv4 address although netip does not: inet_aton
// also takes octal, hex and short forms (010.1.2.3, 0xa.1.2.3, 10.66051, 167838211). Such a host could land inside a
// published range, so it is never left to OpenSSH; the proxy refuses it.
func NumericIPv4Spelling(host string) bool {
	parts := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		digits, set := part, "0123456789"
		if len(part) >= 2 && (part[:2] == "0x" || part[:2] == "0X") {
			digits, set = part[2:], "0123456789abcdefABCDEF"
		} else if part == "" {
			return false
		}
		if strings.Trim(digits, set) != "" {
			return false
		}
	}
	return true
}

// ParseLANPrefixes reads the Match exec's comma-separated canonical prefixes.
func ParseLANPrefixes(value string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, text := range strings.Split(value, ",") {
		prefix, err := netip.ParsePrefix(text)
		if err != nil || prefix != prefix.Masked() || !lanPrefixRoutable(prefix) {
			return nil, fmt.Errorf("invalid LAN prefix %q", text)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

// lanPrefixRoutable is the contract's subnet bound: IPv4 /16../32, IPv6 /48../128.
func lanPrefixRoutable(prefix netip.Prefix) bool {
	if prefix.Addr().Is4() {
		return prefix.Bits() >= 16
	}
	return prefix.Addr().Is6() && !prefix.Addr().Is4In6() && prefix.Addr().Zone() == "" && prefix.Bits() >= 48
}

// maxLANPrefixes bounds the published subnets one fragment routes (the Match line carries them all).
const maxLANPrefixes = 64

// lanHostPatterns decide which hosts run the exact check. Every IPv4 spelling inet_aton reads starts with a digit and
// every IPv6 literal holds a colon, so pattern-per-range globs (which miss 010.1.2.3 or ::ffff:10.1.2.3) are not used.
// A host with a single quote never reaches the exec, which quotes %h in single quotes: OpenSSH before 9.6 put %h
// into the shell unquoted (CVE-2023-51385).
const lanHostPatterns = "0*,1*,2*,3*,4*,5*,6*,7*,8*,9*,*:*,!*'*"

// lanDirectCheck is the exec's arguments after the command. Windows runs Match exec without a POSIX shell, where single
// quotes would reach pb verbatim. shortcut: Windows keeps %h unquoted (needs an OpenSSH with the 9.6 hostname checks).
func lanDirectCheck() string {
	if runtime.GOOS == "windows" {
		return " __ssh-proxy --host %h --direct-check "
	}
	return " __ssh-proxy --host '%h' --direct-check "
}

// lanMatchLine is the fragment's Match line for published subnets. OpenSSH patterns cannot say CIDR, so only a host
// lanHostPatterns match runs the exact check: OpenSSH skips a Match exec once an earlier criterion failed
// (ssh_config(5)). The check is negated, so the proxy applies unless pb answers "connect directly"
// (LANConnectsDirectly).
func lanMatchLine(command string, prefixes []netip.Prefix) (string, error) {
	if !validCertificateCommand(command) || len(prefixes) > maxLANPrefixes {
		return "", ErrOpenSSHConfigConflict
	}
	texts := make([]string, 0, len(prefixes))
	for index, prefix := range prefixes {
		if prefix != prefix.Masked() || !lanPrefixRoutable(prefix) || index > 0 && !lanPrefixLess(prefixes[index-1], prefix) {
			return "", ErrOpenSSHConfigConflict
		}
		texts = append(texts, prefix.String())
	}
	return "Match host \"" + lanHostPatterns + "\" !exec \"" + command + lanDirectCheck() + strings.Join(texts, ",") + "\"\n", nil
}

// parseLANMatchLine reads lanMatchLine's command and prefixes back; parseOwnedOpenSSH re-renders to prove the rest.
func parseLANMatchLine(line string) (string, []netip.Prefix, bool) {
	_, exec, ok := strings.Cut(line, "\" !exec \"")
	command, list, found := strings.Cut(strings.TrimSuffix(exec, "\""), lanDirectCheck())
	if !ok || !found {
		return "", nil, false
	}
	prefixes, err := ParseLANPrefixes(list)
	return command, prefixes, err == nil
}

// SortLANPrefixes puts prefixes in the fragment's order (address, then length) and drops repeats.
func SortLANPrefixes(prefixes []netip.Prefix) []netip.Prefix {
	sorted := slices.Clone(prefixes)
	slices.SortFunc(sorted, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(sorted)
}

func lanPrefixLess(a, b netip.Prefix) bool {
	c := a.Addr().Compare(b.Addr())
	return c < 0 || c == 0 && a.Bits() < b.Bits()
}
