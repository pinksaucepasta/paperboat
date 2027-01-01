package lanscan

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
)

// Where is how this machine reaches a range of addresses now.
type Where struct {
	OnLink   bool         // the range is on a network this machine is in, not behind a router
	Links    int          // how many of its interfaces hold addresses of the range
	Gateways []netip.Addr // the routers of those interfaces, or of the one the way leads out of (IPv4)
}

// WhereIs reads this machine's interfaces and routes for target. It sends nothing.
func WhereIs(target netip.Prefix) (Where, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return Where{}, fmt.Errorf("read this machine's interfaces: %w", err)
	}
	var links [][]netip.Prefix
	for _, each := range interfaces {
		if each.Flags&net.FlagUp == 0 || each.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := each.Addrs()
		if err != nil {
			continue // it went away since the list was read
		}
		links = append(links, prefixesOf(addrs))
	}
	gateways, err := defaultGateways()
	if err != nil {
		return Where{}, err
	}
	return whereIs(target, links, gateways, sourceTo)
}

func whereIs(target netip.Prefix, links [][]netip.Prefix, gateways []netip.Addr, source func(netip.Addr) (netip.Addr, error)) (Where, error) {
	holds := func(link []netip.Prefix, ip netip.Addr) bool {
		return slices.ContainsFunc(link, func(p netip.Prefix) bool { return p.Masked().Contains(ip) })
	}
	var ways [][]netip.Prefix
	for _, link := range links {
		// One address alone, as a tunnel's, is no network.
		if slices.ContainsFunc(link, func(p netip.Prefix) bool { return !p.IsSingleIP() && p.Bits() > 0 && p.Masked().Overlaps(target) }) {
			ways = append(ways, link)
		}
	}
	out := Where{OnLink: len(ways) > 0, Links: len(ways)}
	if !out.OnLink {
		from, err := source(target.Addr())
		if err != nil {
			return out, fmt.Errorf("find the way to %s: %w", target, err)
		}
		for _, link := range links {
			if slices.ContainsFunc(link, func(p netip.Prefix) bool { return p.Addr() == from }) {
				ways = append(ways, link)
			}
		}
	}
	for _, gateway := range gateways {
		if !slices.Contains(out.Gateways, gateway) && slices.ContainsFunc(ways, func(link []netip.Prefix) bool { return holds(link, gateway) }) {
			out.Gateways = append(out.Gateways, gateway)
		}
	}
	return out, nil
}

// sourceTo is the address of this machine the system would send from to target. Connecting a UDP socket sends nothing.
func sourceTo(target netip.Addr) (netip.Addr, error) {
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(target, 9)))
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), nil
}
