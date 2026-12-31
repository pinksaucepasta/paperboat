package daemoncmd

import (
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// feedLANRoutes plugs this OS user's exit node selection into the LAN route table and returns the observer that keeps
// the table's services and the exit rule on the latest viewer snapshot. A change of the exit's state is logged: requests
// to an exit that went offline or was withdrawn are refused, and the log and pb exit status say so. The observer reports
// whether the machines this account may use as exit node, or the short names of hosts, changed; nodes lists the machines.
func feedLANRoutes(stateRoot string, lan *lanroute.Router) (observe func([]api.UserMachine, []api.MachineServicesMachine, daemonrpc.MachineNames, string) bool, nodes func() []localapi.ExitNode) {
	rule := exitnode.NewRule(exitnode.Path(stateRoot), lanroute.LocalPrefixes, func(status exitnode.Status) {
		diagnosticlog.TryInfo("exit node state changed", "state", string(status.State), "machine_id", status.MachineID)
	})
	lan.SetExit(rule)
	// The server lists online machines only, so the names of an offline one are those it was last listed with.
	// shortcut: forgotten when the daemon restarts; the server would have to list the names of offline machines.
	listed := map[[2]string][]string{} // workspace and machine ID to the names of its hosts that stand alone
	return func(machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) bool {
		changed := rule.Observe(machines, services, domain)
		before := lan.Short()
		selected := lanroute.InWorkspace(services, names.Workspace) // only its services have names; the others keep their addresses
		lan.SetServices(lanroute.FromSnapshot(services, names.Owner, lanroute.Names(selected, names.Owner, names.Shared), domain))
		for _, machine := range selected {
			var short []string
			for _, service := range machine.LANServices {
				for _, name := range service.Names {
					if service.Kind == wire.KindHost && !strings.Contains(name, ".") {
						short = append(short, name)
					}
				}
			}
			listed[[2]string{names.Workspace, machine.MachineID}] = short
		}
		offline, away := map[string]string{}, map[string]string{}
		for _, machine := range machines {
			alias := strings.ToLower(machine.Alias)
			if domain == "" || machine.Online {
				continue
			}
			if names.Owner[alias] == machine.ID {
				offline[alias+"."+domain] = machine.Alias
			}
			for _, name := range listed[[2]string{names.Workspace, machine.ID}] {
				if names.Owner[name] == "" { // a machine's own name stays its own
					away[name+"."+domain] = machine.Alias
				}
			}
		}
		blocked := map[string]bool{}
		for _, machine := range selected {
			if alias := strings.ToLower(machine.Alias); domain != "" && names.Owner[alias] == machine.MachineID {
				for _, service := range machine.BlockedServices {
					name := strings.ToLower(service.Name) // under its machine or on its own: a route of either name is found first
					blocked[name+"."+alias+"."+domain], blocked[name+"."+domain] = true, true
				}
			}
		}
		lan.SetRefused(offline, away, blocked)
		changed = changed || !slices.Equal(before, lan.Short()) // the SSH configuration names them
		return changed
	}, rule.Nodes
}
