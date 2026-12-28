package lanscan

import (
	"fmt"
	"net/netip"
	"syscall"

	"golang.org/x/net/route"
)

func defaultGateways() ([]netip.Addr, error) {
	raw, err := route.FetchRIB(syscall.AF_INET, route.RIBTypeRoute, 0)
	if err != nil {
		return nil, fmt.Errorf("read the route table: %w", err)
	}
	messages, err := route.ParseRIB(route.RIBTypeRoute, raw)
	if err != nil {
		return nil, fmt.Errorf("parse the route table: %w", err)
	}
	return gatewaysFromRIB(messages), nil
}

func gatewaysFromRIB(messages []route.Message) []netip.Addr {
	var out []netip.Addr
	for _, message := range messages {
		entry, ok := message.(*route.RouteMessage)
		if !ok || entry.Flags&syscall.RTF_GATEWAY == 0 || entry.Flags&syscall.RTF_HOST != 0 || len(entry.Addrs) <= syscall.RTAX_GATEWAY || len(out) >= maxGateways {
			continue
		}
		destination, isIPv4 := entry.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		gateway, isAddress := entry.Addrs[syscall.RTAX_GATEWAY].(*route.Inet4Addr)
		if isIPv4 && isAddress && destination.IP == [4]byte{} {
			out = append(out, netip.AddrFrom4(gateway.IP))
		}
	}
	return out
}
