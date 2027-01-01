package lanroute

import (
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Listed keeps the short names each machine was last listed with, by workspace and machine ID. The server lists online
// machines only, so the names of an offline one are these.
// The daemon keeps them in a file.
// shortcut: the phone app forgets them when it restarts, until it saves them too.
type Listed map[[2]string][]string

// record replaces machine's names; one it took over is no longer the earlier machine's.
func (l Listed) record(workspace, machine string, names []string) {
	for key, kept := range l {
		if key[0] == workspace && key[1] != machine {
			l[key] = slices.DeleteFunc(kept, func(name string) bool { return slices.Contains(names, name) })
		}
	}
	l[[2]string{workspace, machine}] = names
}

// Offline are the names Router.SetRefused refuses as offline: offline has the machines that are not online, by
// <machine>.<domain>, and away what they published as <name>.<domain>. selected is the workspace's listing, short the
// names of one of its machines that stand alone, owner the machine each local name means, shared those that mean several.
func Offline[T any](l Listed, machines []api.UserMachine, selected []api.MachineServicesMachine, short func(api.MachineServicesMachine) []string, owner map[string]string, shared map[string]T, workspace, domain string) (offline, away map[string]string) {
	for _, machine := range selected {
		l.record(workspace, machine.MachineID, short(machine))
	}
	offline, away = map[string]string{}, map[string]string{}
	free := freeName(selected, owner, shared)
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		if domain == "" || machine.Online {
			continue
		}
		if owner[alias] == machine.ID {
			offline[alias+"."+domain] = machine.Alias
		}
		for _, name := range l[[2]string{workspace, machine.ID}] {
			if free(name) { // a machine's own name stays its own, a shared one answers for neither
				away[name+"."+domain] = machine.Alias
			}
		}
	}
	return offline, away
}
