package lanroute

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Listed keeps the short names each machine was last listed with, by workspace and machine ID. The server lists online
// machines only, so the names of an offline one are these.
// shortcut: forgotten when the process restarts; the server would have to list the names of offline machines.
type Listed map[[2]string][]string

// Offline are the names Router.SetRefused refuses as offline: offline has the machines that are not online, by
// <machine>.<domain>, and away what they published as <name>.<domain>. selected is the workspace's listing, short the
// names of one of its machines that stand alone, owner the machine each local name means.
func (l Listed) Offline(machines []api.UserMachine, selected []api.MachineServicesMachine, short func(api.MachineServicesMachine) []string, owner map[string]string, workspace, domain string) (offline, away map[string]string) {
	for _, machine := range selected {
		l[[2]string{workspace, machine.MachineID}] = short(machine)
	}
	offline, away = map[string]string{}, map[string]string{}
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		if domain == "" || machine.Online {
			continue
		}
		if owner[alias] == machine.ID {
			offline[alias+"."+domain] = machine.Alias
		}
		for _, name := range l[[2]string{workspace, machine.ID}] {
			if owner[name] == "" { // a machine's own name stays its own
				away[name+"."+domain] = machine.Alias
			}
		}
	}
	return offline, away
}
