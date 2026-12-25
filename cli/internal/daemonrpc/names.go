package daemonrpc

import (
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

// NamedMachine is a machine's ID and the name it carries.
type NamedMachine struct{ ID, Alias string }

// MachineNames is which machine each lower-cased name means. Owner holds the names that mean one machine;
// Shared the names more than one machine carries, with their machine IDs: those answer for neither, so a name
// never leads to the wrong machine (the phone app's inventory does the same, cli/mobile/machines.go).
type MachineNames struct {
	Owner  map[string]string
	Shared map[string][]string
	// Workspace is the selected one, whose machines these are.
	Workspace string
	// Domains are the domains its machines' names work under, the one to show first at the front. DomainsUnknown: the workspaces
	// could not be listed.
	Domains        []string
	DomainsUnknown bool
}

// maxNamedMachines bounds the name table: the routed limit with room for offline, revoked and deleted machines.
const maxNamedMachines = 4 * peernetwork.MaxEndpoints

// NameMachines names the machines of one workspace: a name two of them carry is shared and answers for neither.
func NameMachines(machines []NamedMachine) MachineNames {
	machines = machines[:min(len(machines), maxNamedMachines)] // shortcut: past the cap a machine has no name; raise it with the routed limit
	names := MachineNames{Owner: map[string]string{}, Shared: map[string][]string{}}
	claims := map[string][]string{}
	for _, machine := range machines {
		name := strings.ToLower(machine.Alias)
		if name != "" && !slices.Contains(claims[name], machine.ID) {
			claims[name] = append(claims[name], machine.ID)
		}
	}
	for name, ids := range claims {
		if len(ids) == 1 {
			names.Owner[name] = ids[0]
		} else {
			slices.Sort(ids)
			names.Shared[name] = ids
		}
	}
	return names
}
