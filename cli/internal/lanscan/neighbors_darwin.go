package lanscan

import (
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/net/route"
)

// readNeighbors reads the IPv4 neighbour (ARP) table from the routing sysctl (NET_RT_FLAGS with RTF_LLINFO), the
// same source as `arp -an`.
func readNeighbors() ([]neighbor, error) {
	raw, err := route.FetchRIB(syscall.AF_INET, route.RIBType(syscall.NET_RT_FLAGS), syscall.RTF_LLINFO)
	if err != nil {
		return nil, fmt.Errorf("read the ARP table: %w", err)
	}
	messages, err := route.ParseRIB(route.RIBType(syscall.NET_RT_FLAGS), raw)
	if err != nil {
		return nil, fmt.Errorf("parse the ARP table: %w", err)
	}
	return neighborsFromRIB(messages), nil
}

// neighborsFromRIB keeps link-layer route entries whose destination is IPv4 and whose gateway is a usable MAC.
func neighborsFromRIB(messages []route.Message) []neighbor {
	var rows []neighbor
	for _, message := range messages {
		entry, ok := message.(*route.RouteMessage)
		if !ok || entry.Flags&syscall.RTF_LLINFO == 0 || len(entry.Addrs) <= syscall.RTAX_GATEWAY || len(rows) >= MaxItems {
			continue
		}
		destination, isIPv4 := entry.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		link, isLink := entry.Addrs[syscall.RTAX_GATEWAY].(*route.LinkAddr)
		if !isIPv4 || !isLink {
			continue
		}
		mac := net.HardwareAddr(append([]byte(nil), link.Addr...))
		if usableMAC(mac) {
			rows = append(rows, neighbor{ip: netip.AddrFrom4(destination.IP), mac: mac})
		}
	}
	return rows
}
