package daemoncmd

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// maxPortRanges bounds one service's port set (wire.MaxPortRanges, 128).
const maxPortRanges = wire.MaxPortRanges

// portSet is a published LAN service's known ports: sorted, merged, non-adjacent ranges; empty is "no ports yet".
type portSet [][2]uint16

var errPortSet = errors.New(`a service port set is ports and ranges like "22,80,8000-8100" (at most 128 ranges)`)

// parseServicePorts reads a service's canonical port set, TCP and UDP ("22,80,8000-8100,53/udp").
func parseServicePorts(value string) (tcp, udp portSet, err error) {
	tcpPorts, udpPorts := wire.SplitPorts(value)
	if tcp, err = parsePorts(tcpPorts); err == nil {
		udp, err = parsePorts(udpPorts)
	}
	return tcp, udp, err
}

// parsePorts reads the canonical ports of one protocol ("22,80,8000-8100", "" for none). Any other spelling
// (unsorted, overlapping, padded, "all") is refused, so one set has one form.
func parsePorts(value string) (portSet, error) {
	if value == "" {
		return nil, nil
	}
	if len(value) > maxPortRanges*12 {
		return nil, errPortSet
	}
	var set portSet
	for _, part := range strings.Split(value, ",") {
		low, high, isRange := strings.Cut(part, "-")
		first, err := parsePort(low)
		last := first
		if err == nil && isRange {
			last, err = parsePort(high)
		}
		if err != nil || last < first || (isRange && last == first) {
			return nil, errPortSet
		}
		set = append(set, [2]uint16{first, last})
	}
	if len(set) > maxPortRanges {
		return nil, errPortSet
	}
	for i := 1; i < len(set); i++ {
		if uint32(set[i][0]) <= uint32(set[i-1][1])+1 { // sorted and merged: ranges never touch
			return nil, errPortSet
		}
	}
	return set, nil
}

func parsePort(value string) (uint16, error) {
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 || number > 65535 || value != strconv.Itoa(number) {
		return 0, errPortSet
	}
	return uint16(number), nil
}

// ports lists the set's ports in order, at most limit of them.
func (s portSet) ports(limit int) []int {
	var ports []int
	for _, r := range s {
		for port := int(r[0]); port <= int(r[1]) && len(ports) < limit; port++ {
			ports = append(ports, port)
		}
	}
	return ports
}

// listened is the ports to listen on when the set holds more than limit: web ports first, then the lowest.
func (s portSet) listened(limit int) []int {
	out := s.ports(65535)
	if len(out) <= limit {
		return out
	}
	web := func(port int) int {
		if slices.Contains(wire.WebPorts, port) {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b int) int { return web(a) - web(b) })
	out = out[:limit]
	slices.Sort(out)
	return out
}
