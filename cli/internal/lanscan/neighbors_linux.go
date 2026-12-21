package lanscan

import (
	"fmt"
	"os"
)

// readNeighbors reads the IPv4 neighbour (ARP) table.
// shortcut: IPv4 only (/proc/net/arp); add IPv6 neighbours through netlink RTM_GETNEIGH when v6-only LANs matter.
func readNeighbors() ([]neighbor, error) {
	file, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, fmt.Errorf("open the ARP table: %w", err)
	}
	defer file.Close()
	return parseProcARP(file), nil
}
