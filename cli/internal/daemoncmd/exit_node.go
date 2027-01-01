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
	listed := loadShortNames(stateRoot)
	return func(machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) bool {
		changed := rule.Observe(machines, services, domain)
		before := lan.Short()
		selected := lanroute.InWorkspace(services, names.Workspace) // only its services have names; the others keep their addresses
		lan.SetServices(lanroute.FromSnapshot(services, names.Owner, lanroute.Names(selected, names.Owner, names.Shared), domain))
		offline, away := lanroute.Offline(listed.hosts, machines, selected, hostShortNames, names.Owner, names.Shared, names.Workspace, domain)
		_, offlinePorts := lanroute.Offline(listed.ports, machines, selected, portShortNames, names.Owner, names.Shared, names.Workspace, domain)
		listed.save(machines)
		lan.SetOfflinePorts(offlinePorts)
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

// portShortNames are the names of a machine's published apps that stand alone.
func portShortNames(machine api.MachineServicesMachine) []string {
	var short []string
	for _, port := range machine.TopLevelNames {
		if wire.ValidPortName(port.Name) {
			short = append(short, port.Name)
		}
	}
	return short
}

// hostShortNames are the names of a machine's hosts that stand alone.
func hostShortNames(machine api.MachineServicesMachine) []string {
	var short []string
	for _, service := range machine.LANServices {
		for _, name := range service.Names {
			if service.Kind == wire.KindHost && !strings.Contains(name, ".") {
				short = append(short, name)
			}
		}
	}
	return short
}
