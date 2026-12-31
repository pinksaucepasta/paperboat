package lanscan

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// readNeighbors reads the IPv4 neighbour (ARP) table and the IPv6 one. A kernel or container without IPv6 has only the
// first.
func readNeighbors() ([]neighbor, error) {
	file, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, fmt.Errorf("open the ARP table: %w", err)
	}
	defer file.Close()
	rows := parseProcARP(file)
	if table, err := syscall.NetlinkRIB(unix.RTM_GETNEIGH, unix.AF_INET6); err == nil {
		rows = append(rows, parseNeighborMessages(table)...)
	}
	return rows[:min(len(rows), MaxItems)], nil
}

// resolvedStates are the states of a row that holds a MAC (as `ip -6 neigh` shows it).
const resolvedStates = unix.NUD_REACHABLE | unix.NUD_STALE | unix.NUD_DELAY | unix.NUD_PROBE | unix.NUD_PERMANENT

// parseNeighborMessages reads the answer to RTM_GETNEIGH: per row a struct ndmsg (state at 8..10) and its attributes.
func parseNeighborMessages(table []byte) []neighbor {
	messages, err := syscall.ParseNetlinkMessage(table)
	if err != nil {
		return nil
	}
	var rows []neighbor
	for _, message := range messages {
		if message.Header.Type != unix.RTM_NEWNEIGH || len(message.Data) < unix.SizeofNdMsg || binary.NativeEndian.Uint16(message.Data[8:])&resolvedStates == 0 {
			continue
		}
		var row neighbor
		for rest := message.Data[unix.SizeofNdMsg:]; len(rest) >= unix.SizeofRtAttr; {
			length := int(binary.NativeEndian.Uint16(rest))
			if length < unix.SizeofRtAttr || length > len(rest) {
				break
			}
			value := rest[unix.SizeofRtAttr:length]
			switch binary.NativeEndian.Uint16(rest[2:]) {
			case unix.NDA_DST:
				row.ip, _ = netip.AddrFromSlice(value)
			case unix.NDA_LLADDR:
				row.mac = net.HardwareAddr(append([]byte(nil), value...))
			}
			rest = rest[min((length+3)&^3, len(rest)):] // attributes are aligned to 4 bytes
		}
		if row.ip.Is6() && usableMAC(row.mac) {
			rows = append(rows, row)
		}
	}
	return rows
}
