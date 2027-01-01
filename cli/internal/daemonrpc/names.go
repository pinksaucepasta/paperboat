package daemonrpc

import (
	"slices"
	"strings"
)

// NamedMachine is a machine's ID and the name it carries.
type NamedMachine struct{ ID, Alias string }

// MachineNames is which machine each lower-cased name means. Owner holds the names that mean one machine;
// Shared the names more than one machine carries, with their machine IDs: those answer for neither, so a name
// never leads to the wrong machine (the phone app's inventory does the same, cli/appcore/machines.go).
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

// NameMachines names the machines of one workspace: a name two of them carry is shared and answers for neither.
func NameMachines(machines []NamedMachine) MachineNames {
	names := MachineNames{Owner: map[string]string{}, Shared: map[string][]string{}}
	claims, seen := map[string][]string{}, map[NamedMachine]bool{}
	for _, machine := range machines {
		machine.Alias = strings.ToLower(machine.Alias)
		if machine.Alias != "" && !seen[machine] {
			seen[machine] = true
			claims[machine.Alias] = append(claims[machine.Alias], machine.ID)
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
