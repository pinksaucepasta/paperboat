package lanscan

import (
	"fmt"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

func defaultGateways() ([]netip.Addr, error) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_INET, &table); err != nil {
		return nil, fmt.Errorf("read the route table: %w", err)
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	var out []netip.Addr
	for _, row := range table.Rows() {
		next := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.NextHop))
		if row.DestinationPrefix.PrefixLength == 0 && next.Addr != [4]byte{} && len(out) < maxGateways {
			out = append(out, netip.AddrFrom4(next.Addr))
		}
	}
	return out, nil
}
