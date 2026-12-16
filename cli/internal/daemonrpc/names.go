package daemonrpc

import (
	"slices"
	"strings"
)

// NamedMachine is a machine's ID and the name it carries.
type NamedMachine struct{ ID, Alias string }

// MachineNames is which machine each lower-cased name means. Owner holds the names that mean one machine;
// Shared the names more than one machine carries, with their machine IDs: those answer for neither, so a name
// never leads to the wrong machine (the phone app's inventory does the same, cli/mobile/machines.go).
type MachineNames struct {
	Owner  map[string]string
	Shared map[string][]string
}

// NameMachines names machines group by group: each group claims only the names earlier groups left free, so the
// selected workspace's machines come first and keep their names. Within a group a name two machines carry is shared.
func NameMachines(groups ...[]NamedMachine) MachineNames {
	names := MachineNames{Owner: map[string]string{}, Shared: map[string][]string{}}
	for _, group := range groups {
		claims := map[string][]string{}
		for _, machine := range group {
			name := strings.ToLower(machine.Alias)
			if name == "" || names.Owner[name] != "" || names.Shared[name] != nil || slices.Contains(claims[name], machine.ID) {
				continue
			}
			claims[name] = append(claims[name], machine.ID)
		}
		for name, ids := range claims {
			if len(ids) == 1 {
				names.Owner[name] = ids[0]
			} else {
				slices.Sort(ids)
				names.Shared[name] = ids
			}
		}
	}
	return names
}
