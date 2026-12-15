package managedssh

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// SSH to published LAN services (contract §5): `ssh user@<svc>.<machine>.<domain>` reaches a host service and
// `ssh user@<ip>` an address inside a published subnet, both through the machine that published them. The LAN host
// keeps its own host keys in the user's normal known_hosts: pb pins nothing and offers no managed certificate.

var (
	// ErrServiceHostInvalid is a host that is not <service>.<machine>.<domain>.
	ErrServiceHostInvalid = errors.New("SSH host is not <service>.<machine>.<domain>")
	// ErrLANAddressUnpublished is an address inside no subnet service the viewer may reach.
	ErrLANAddressUnpublished = errors.New("no Paperboat service you can reach contains this address; publish its network with `pb service publish <machine> <cidr>`, or ask the publisher for access")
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

// LANPortPublished reports whether port is in a service's canonical port set: "all" or "22,80,8000-8100". Text that
// is not a canonical set allows nothing.
func LANPortPublished(ports string, port uint16) bool {
	if port == 0 || ports == "" {
		return false
	}
	if ports == "all" {
		return true
	}
	for _, part := range strings.Split(ports, ",") {
		lowText, highText, isRange := strings.Cut(part, "-")
		if !isRange {
			highText = lowText
		}
		low, lowErr := strconv.ParseUint(lowText, 10, 16)
		high, highErr := strconv.ParseUint(highText, 10, 16)
		if lowErr != nil || highErr != nil || low == 0 || high < low {
			return false
		}
		if uint64(port) >= low && uint64(port) <= high {
			return true
		}
	}
	return false
}

// LANSubnetRoute is one published subnet service the viewer may reach.
type LANSubnetRoute struct {
	MachineID    string
	MachineAlias string
	ServiceID    string
	ServiceName  string
	Prefix       netip.Prefix
	Ports        string
}

// LANSubnetAmbiguousError is an address inside subnets published by more than one machine.
type LANSubnetAmbiguousError struct {
	Address  netip.Addr
	Machines []string
}

func (e *LANSubnetAmbiguousError) Error() string {
	return fmt.Sprintf("%s is inside services published by several machines (%s); pick one with `pb ssh --via <machine> user@%s`", e.Address, strings.Join(e.Machines, ", "), e.Address)
}

// LANAddressLocalError is an address on one of this computer's own networks, or inside a published range that
// overlaps one: Paperboat never takes such an address over (contract §0).
type LANAddressLocalError struct {
	Address netip.Addr
	Local   netip.Prefix
}

func (e *LANAddressLocalError) Error() string {
	return fmt.Sprintf("%s is on, or published in a range that overlaps, this computer's own network %s; Paperboat does not route it. Connect to it directly here, or from another network", e.Address, e.Local)
}

// MatchLANSubnet picks the subnet service that carries address. via, when set, is the machine alias or ID the user
// chose; without it the address must be inside services of exactly one machine. A machine's most specific prefix wins.
func MatchLANSubnet(address netip.Addr, routes []LANSubnetRoute, local []netip.Prefix, via string) (LANSubnetRoute, error) {
	address = address.Unmap()
	if !address.IsValid() || address.Zone() != "" {
		return LANSubnetRoute{}, ErrLANAddressUnpublished
	}
	for _, network := range local {
		if network.Contains(address) {
			return LANSubnetRoute{}, &LANAddressLocalError{Address: address, Local: network}
		}
	}
	best := map[string]LANSubnetRoute{}
	viaKnown := false
	for _, route := range routes {
		if !route.Prefix.IsValid() || !route.Prefix.Contains(address) {
			continue
		}
		if via != "" && route.MachineID != via && !strings.EqualFold(route.MachineAlias, via) {
			continue
		}
		viaKnown = true
		if overlap, ok := overlappingLocal(route.Prefix, local); ok {
			return LANSubnetRoute{}, &LANAddressLocalError{Address: address, Local: overlap}
		}
		if current, ok := best[route.MachineID]; !ok || route.Prefix.Bits() > current.Prefix.Bits() {
			best[route.MachineID] = route
		}
	}
	switch len(best) {
	case 1:
		for _, route := range best {
			return route, nil
		}
	case 0:
		if via != "" && !viaKnown {
			return LANSubnetRoute{}, fmt.Errorf("%s publishes no service you can reach that contains %s: %w", via, address, ErrLANAddressUnpublished)
		}
		return LANSubnetRoute{}, ErrLANAddressUnpublished
	}
	machines := make([]string, 0, len(best))
	for _, route := range best {
		machines = append(machines, route.MachineAlias)
	}
	slices.Sort(machines)
	return LANSubnetRoute{}, &LANSubnetAmbiguousError{Address: address, Machines: machines}
}

func overlappingLocal(prefix netip.Prefix, local []netip.Prefix) (netip.Prefix, bool) {
	for _, network := range local {
		if network.Overlaps(prefix) {
			return network, true
		}
	}
	return netip.Prefix{}, false
}

// LANConnectsDirectly is the fragment's Match exec check: true (OpenSSH connects on its own) unless host is an IP
// literal inside one of prefixes that overlaps none of this computer's networks. The fragment runs it negated, so any
// failure to answer (pb missing, a crash) sends the connection to pb's proxy, which refuses it with a reason, instead
// of onto whatever network this computer is on now (fails closed).
func LANConnectsDirectly(host string, prefixes, local []netip.Prefix) bool {
	address, err := netip.ParseAddr(host)
	if err != nil || address.Zone() != "" {
		return true
	}
	address = address.Unmap()
	for _, prefix := range prefixes {
		if _, overlaps := overlappingLocal(prefix, local); prefix.Contains(address) && !overlaps {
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

// LocalInterfacePrefixes lists the networks of this computer's interfaces.
func LocalInterfacePrefixes() ([]netip.Prefix, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list this computer's network interfaces: %w", err)
	}
	var prefixes []netip.Prefix
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(network.IP)
		ones, bits := network.Mask.Size()
		if !ok || bits == 0 {
			continue
		}
		if ip.Is4In6() && bits == 128 {
			ones -= 96
		}
		if prefix, err := ip.Unmap().Prefix(ones); err == nil {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes, nil
}

// maxLANPrefixes bounds the published subnets one fragment routes (the Match line carries them all).
const maxLANPrefixes = 64

const lanDirectCheck = " __ssh-proxy --host %h --direct-check "

// lanMatchLine is the fragment's Match line for published subnets. OpenSSH patterns cannot say CIDR, so the host
// patterns are a cheap superset (a.b.* below /24, a.b.c.* from /24, *:* for IPv6) and only a host they match runs the
// exact check: OpenSSH skips a Match exec once an earlier criterion failed (ssh_config(5)). The check is negated, so
// the proxy applies unless pb answers "connect directly" (LANConnectsDirectly).
func lanMatchLine(command string, prefixes []netip.Prefix) (string, error) {
	if !validCertificateCommand(command) || len(prefixes) > maxLANPrefixes {
		return "", ErrOpenSSHConfigConflict
	}
	var patterns, texts []string
	for index, prefix := range prefixes {
		if prefix != prefix.Masked() || !lanPrefixRoutable(prefix) || index > 0 && !lanPrefixLess(prefixes[index-1], prefix) {
			return "", ErrOpenSSHConfigConflict
		}
		pattern := "*:*"
		if octets := prefix.Addr().As4(); prefix.Addr().Is4() && prefix.Bits() < 24 {
			pattern = fmt.Sprintf("%d.%d.*", octets[0], octets[1])
		} else if prefix.Addr().Is4() {
			pattern = fmt.Sprintf("%d.%d.%d.*", octets[0], octets[1], octets[2])
		}
		if !slices.Contains(patterns, pattern) {
			patterns = append(patterns, pattern)
		}
		texts = append(texts, prefix.String())
	}
	return "Match host \"" + strings.Join(patterns, ",") + "\" !exec \"" + command + lanDirectCheck + strings.Join(texts, ",") + "\"\n", nil
}

// parseLANMatchLine reads lanMatchLine's command and prefixes back; parseOwnedOpenSSH re-renders to prove the rest.
func parseLANMatchLine(line string) (string, []netip.Prefix, bool) {
	_, exec, ok := strings.Cut(line, "\" !exec \"")
	command, list, found := strings.Cut(strings.TrimSuffix(exec, "\""), lanDirectCheck)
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
