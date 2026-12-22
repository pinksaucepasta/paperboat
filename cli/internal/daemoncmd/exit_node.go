package daemoncmd

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// feedLANRoutes plugs this OS user's exit node selection into the LAN route table and returns the observer that keeps
// the table's services and the exit rule on the latest viewer snapshot. A change of the exit's state is logged: requests
// to an exit that went offline or was withdrawn are refused, and the log and pb exit status say so.
func feedLANRoutes(stateRoot string, lan *lanroute.Router) func([]api.UserMachine, []api.MachineServicesMachine, daemonrpc.MachineNames, string) {
	rule := exitnode.NewRule(exitnode.Path(stateRoot), lanroute.LocalPrefixes, func(status exitnode.Status) {
		diagnosticlog.TryInfo("exit node state changed", "state", string(status.State), "machine_id", status.MachineID)
	})
	lan.SetExit(rule)
	return func(machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) {
		rule.Observe(machines, services, domain)
		lan.SetServices(lanServices(services, names, domain))
	}
}

// lanServices are the snapshot's LAN services as routes. Machines that share a name answer for neither: their services
// have no name, only an address.
func lanServices(services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) []lanroute.Service {
	var out []lanroute.Service
	for _, machine := range services {
		alias := strings.ToLower(machine.Alias)
		for _, item := range machine.LANServices {
			service := lanroute.Service{ID: item.ID, MachineID: machine.MachineID, Machine: machine.Alias, Kind: item.Kind, Target: item.Target}
			if domain != "" && names.Owner[alias] == machine.MachineID {
				service.Host = alias + "." + domain
				if item.Kind == "host" {
					service.Host = strings.ToLower(item.Name) + "." + service.Host
				}
			}
			out = append(out, service)
		}
	}
	return out
}
