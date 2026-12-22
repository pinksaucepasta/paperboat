package daemoncmd

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// routableWithinLimits keeps what the machine guard serves one daemon: the first MaxRoutedMachines machines by ID
// (the same ones every time), each with its lowest ports, shared out evenly, up to MaxMachineListeners. It returns how
// many machines and ports were left out. TCP ports come first; UDP ports share what they leave.
func routableWithinLimits(peers []*daemonrpc.PeerUpdate) (kept []*daemonrpc.PeerUpdate, machines, ports int) {
	for _, peer := range peers {
		if peer != nil && peer.GetApproved() && peer.GetOnline() && peer.GetAlias() != "" && len(peer.GetExportedPorts())+len(peer.GetUDPPorts()) > 0 {
			kept = append(kept, peer)
		}
	}
	if len(kept) > machineguard.MaxRoutedMachines {
		slices.SortFunc(kept, func(a, b *daemonrpc.PeerUpdate) int { return strings.Compare(a.GetPeerId(), b.GetPeerId()) })
		machines = len(kept) - machineguard.MaxRoutedMachines
		kept = kept[:machineguard.MaxRoutedMachines]
	}
	tcp := evenShare(kept, (*daemonrpc.PeerUpdate).GetExportedPorts, machineguard.MaxMachineListeners)
	udp := evenShare(kept, (*daemonrpc.PeerUpdate).GetUDPPorts, machineguard.MaxMachineListeners-tcp.total)
	for i, peer := range kept {
		if len(peer.GetExportedPorts()) > tcp.each || len(peer.GetUDPPorts()) > udp.each {
			trimmed := *peer
			trimmed.ExportedPorts, trimmed.UDPPorts = lowest(peer.GetExportedPorts(), tcp.each), lowest(peer.GetUDPPorts(), udp.each)
			kept[i] = &trimmed
		}
	}
	return kept, machines, tcp.left + udp.left
}

func lowest(ports []int32, limit int) []int32 {
	if len(ports) <= limit {
		return ports
	}
	return slices.Sorted(slices.Values(ports))[:limit]
}

// portShare is how many ports each machine may serve, how many that is in all, and how many it leaves out.
type portShare struct{ each, total, left int }

func evenShare(peers []*daemonrpc.PeerUpdate, ports func(*daemonrpc.PeerUpdate) []int32, limit int) portShare {
	total, longest := 0, 0
	for _, peer := range peers {
		total, longest = total+len(ports(peer)), max(longest, len(ports(peer)))
	}
	if total <= limit {
		return portShare{longest, total, 0}
	}
	share := func(each int) (sum int) {
		for _, peer := range peers {
			sum += min(each, len(ports(peer)))
		}
		return sum
	}
	for share(longest) > limit { // at most 65535 ports; halve, then climb back
		longest /= 2
	}
	for share(longest+1) <= limit {
		longest++
	}
	return portShare{longest, share(longest), total - share(longest)}
}

// browserAliasSet collects browser names up to the machine guard's limits and counts the ones left out.
type browserAliasSet struct {
	names          map[string]string
	bytes, skipped int
}

func (s *browserAliasSet) add(name, target string) bool {
	size := len(name) + len(target)
	if _, exists := s.names[name]; exists {
		return true
	}
	if len(s.names) >= machineguard.MaxBrowserAliases || s.bytes+size > machineguard.MaxBrowserAliasBytes {
		s.skipped++
		return false
	}
	s.names[name] = target
	s.bytes += size
	return true
}

func overLimitDetail(machines, ports, browserNames int) string {
	var parts []string
	for _, part := range []struct {
		count int
		what  string
	}{{machines, "machines"}, {ports, "machine ports"}, {browserNames, "browser names"}} {
		if part.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", part.count, part.what))
		}
	}
	return strings.Join(parts, ", ")
}

// sharedNamesDetail is pb doctor's list of the names that answer for neither machine, each with its machines.
func sharedNamesDetail(shared map[string][]string) string {
	const shown = 5 // shortcut: a long list is cut to its first names; pb machine list shows them all
	names := slices.Sorted(maps.Keys(shared))
	var parts []string
	for _, name := range names[:min(len(names), shown)] {
		parts = append(parts, name+" ("+strings.Join(shared[name], ", ")+")")
	}
	if len(names) > shown {
		parts = append(parts, fmt.Sprintf("and %d more", len(names)-shown))
	}
	return strings.Join(parts, "; ")
}
