package localdaemon

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// bugreportStatus is the daemon status a support bundle holds. Each peer keeps only how this machine reaches it (path,
// relay region, readiness, NAT facts, health; F21-06) and nothing that identifies it or its owner: no id, name, owner,
// tags, platform, SSH user, host keys or home directory (X-42). The fields are copied by name, so a field added to the
// snapshot later stays out of bug reports until it is listed here. The daemon's own snapshot is not changed.
func bugreportStatus(snapshot localapi.Snapshot) ([]byte, error) {
	peers := make([]localapi.MachineStatus, len(snapshot.Machines))
	for i, m := range snapshot.Machines {
		peers[i] = localapi.MachineStatus{
			Eligible: m.Eligible, RuntimeState: m.RuntimeState, ActiveConsumers: m.ActiveConsumers, SelectedPath: m.SelectedPath,
			TransportConsumers: m.TransportConsumers, StandbyPath: m.StandbyPath, RelayRegion: m.RelayRegion,
			TransferReadiness: m.TransferReadiness, PreviewReadiness: m.PreviewReadiness, SSHReadiness: m.SSHReadiness,
			NATMappingIPv4: m.NATMappingIPv4, NATMappingIPv6: m.NATMappingIPv6, CaptivePortal: m.CaptivePortal, PMTU: m.PMTU,
			RouterProtocol: m.RouterProtocol, RouterMapping: m.RouterMapping, MappingLifetime: m.MappingLifetime,
			UpdateHealth: m.UpdateHealth, Health: m.Health,
		}
	}
	// Health prose names peers by their alias ("No path to <alias>"): it gets a number instead (X-42).
	rename := peerAliasRenamer(snapshot.Machines)
	for i := range peers {
		peers[i].Health = renameHealth(peers[i].Health, rename)
	}
	snapshot.Health = renameHealth(snapshot.Health, rename)
	snapshot.Machines = peers
	return json.Marshal(snapshot)
}

// peerAliasRenamer replaces every peer's alias, where it stands as a whole name, with "machine-<n>".
func peerAliasRenamer(machines []localapi.MachineStatus) func(string) string {
	numbers := map[string]string{}
	var aliases []string
	for i, m := range machines {
		if m.Alias != "" && numbers[m.Alias] == "" {
			numbers[m.Alias] = "machine-" + strconv.Itoa(i+1)
			aliases = append(aliases, regexp.QuoteMeta(m.Alias))
		}
	}
	if len(aliases) == 0 {
		return func(text string) string { return text }
	}
	// Longest first, so "studio-mac" is not read as "studio".
	slices.SortFunc(aliases, func(a, b string) int { return len(b) - len(a) })
	pattern := regexp.MustCompile(`(^|[^A-Za-z0-9_-])(` + strings.Join(aliases, "|") + `)($|[^A-Za-z0-9_-])`)
	return func(text string) string {
		// A match consumes its delimiters: a second pass takes a name that shared one with the first.
		for range 2 {
			text = pattern.ReplaceAllStringFunc(text, func(match string) string {
				parts := pattern.FindStringSubmatch(match)
				return parts[1] + numbers[parts[2]] + parts[3]
			})
		}
		return text
	}
}

// renameHealth returns a copy: the daemon's own snapshot keeps its names.
func renameHealth(items []localapi.HealthItem, rename func(string) string) []localapi.HealthItem {
	result := slices.Clone(items)
	for i := range result {
		result[i].Title, result[i].Recovery = rename(result[i].Title), rename(result[i].Recovery)
	}
	return result
}
