package lanscan

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// usableMAC refuses empty, all-zero and broadcast/multicast link addresses (incomplete or group entries).
func usableMAC(mac net.HardwareAddr) bool {
	return len(mac) == 6 && mac[0]&1 == 0 && strings.Trim(mac.String(), "0:") != ""
}

// parseProcARP reads Linux /proc/net/arp:
//
//	IP address       HW type     Flags       HW address            Mask     Device
//	192.168.1.1      0x1         0x2         aa:bb:cc:dd:ee:ff     *        eth0
//
// keeping complete entries (flag ATF_COM 0x2) with a usable MAC. At most MaxItems rows.
func parseProcARP(r io.Reader) []neighbor {
	var rows []neighbor
	scanner := bufio.NewScanner(io.LimitReader(r, 1<<20))
	scanner.Scan() // header
	for scanner.Scan() && len(rows) < MaxItems {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 6 {
			continue
		}
		ip, ipErr := netip.ParseAddr(fields[0])
		flags, flagsErr := strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 32)
		mac, macErr := net.ParseMAC(fields[3])
		if ipErr == nil && flagsErr == nil && macErr == nil && flags&0x2 != 0 && usableMAC(mac) {
			rows = append(rows, neighbor{ip: ip, mac: mac})
		}
	}
	return rows
}

// Windows MIB_IPNET_TABLE2 layout (netioapi.h, 64-bit and 32-bit alike): ULONG NumEntries, then MIB_IPNET_ROW2[]
// 8-byte aligned. A row is 88 bytes: SOCKADDR_INET Address (0..28: family u16, IPv4 at 4..8 or IPv6 at 8..24),
// InterfaceIndex (28), InterfaceLuid (32), PhysicalAddress[32] (40), PhysicalAddressLength (72), State (76), ...
const (
	ipnetRowsOffset = 8
	ipnetRowSize    = 88
	afInet          = 2
	afInet6         = 23
	nlNeighborProbe = 2 // states from Probe up (Delay, Stale, Reachable, Permanent) carry a resolved MAC
)

// parseIPNetTable2 reads the bytes of a MIB_IPNET_TABLE2 returned by GetIpNetTable2. At most MaxItems rows.
func parseIPNetTable2(table []byte) []neighbor {
	if len(table) < ipnetRowsOffset {
		return nil
	}
	count := int(binary.LittleEndian.Uint32(table))
	var rows []neighbor
	for index := 0; index < count && len(rows) < MaxItems; index++ {
		start := ipnetRowsOffset + index*ipnetRowSize
		if start+ipnetRowSize > len(table) {
			break
		}
		row := table[start : start+ipnetRowSize]
		var ip netip.Addr
		switch binary.LittleEndian.Uint16(row) {
		case afInet:
			ip = netip.AddrFrom4([4]byte(row[4:8]))
		case afInet6:
			ip = netip.AddrFrom16([16]byte(row[8:24]))
		default:
			continue
		}
		length := binary.LittleEndian.Uint32(row[72:])
		state := binary.LittleEndian.Uint32(row[76:])
		if length != 6 || state < nlNeighborProbe {
			continue
		}
		mac := net.HardwareAddr(append([]byte(nil), row[40:46]...))
		if usableMAC(mac) {
			rows = append(rows, neighbor{ip: ip, mac: mac})
		}
	}
	return rows
}

const maxGateways = 16

// parseProcRoute reads the default gateways from Linux /proc/net/route:
//
//	Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
//	eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
//
// where an address is its four bytes in the order of a little-endian number.
func parseProcRoute(r io.Reader) []netip.Addr {
	var out []netip.Addr
	scanner := bufio.NewScanner(io.LimitReader(r, 1<<20))
	scanner.Scan() // header
	for scanner.Scan() && len(out) < maxGateways {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		gateway, gatewayErr := strconv.ParseUint(fields[2], 16, 32)
		flags, flagsErr := strconv.ParseUint(fields[3], 16, 32)
		if gatewayErr == nil && flagsErr == nil && gateway != 0 && flags&0x2 != 0 { // RTF_GATEWAY
			out = append(out, netip.AddrFrom4([4]byte(binary.LittleEndian.AppendUint32(nil, uint32(gateway)))))
		}
	}
	return out
}
