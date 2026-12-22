package daemoncmd

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// feedLANRoutes plugs this OS user's exit node selection into the LAN route table and returns the observer that keeps
// the table's services and the exit rule on the latest viewer snapshot. A change of the exit's state is logged: requests
// to an exit that went offline or was withdrawn are refused, and the log and pb exit status say so. The observer reports
// whether the machines this account may use as exit node changed; nodes lists them.
func feedLANRoutes(stateRoot string, lan *lanroute.Router) (observe func([]api.UserMachine, []api.MachineServicesMachine, daemonrpc.MachineNames, string) bool, nodes func() []localapi.ExitNode) {
	rule := exitnode.NewRule(exitnode.Path(stateRoot), lanroute.LocalPrefixes, func(status exitnode.Status) {
		diagnosticlog.TryInfo("exit node state changed", "state", string(status.State), "machine_id", status.MachineID)
	})
	lan.SetExit(rule)
	return func(machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) bool {
		changed := rule.Observe(machines, services, domain)
		lan.SetServices(lanroute.FromSnapshot(services, names.Owner, domain))
		offline := map[string]string{}
		for _, machine := range machines {
			if alias := strings.ToLower(machine.Alias); domain != "" && !machine.Online && names.Owner[alias] == machine.ID {
				offline[alias+"."+domain] = machine.Alias
			}
		}
		blocked := map[string]bool{}
		for _, machine := range services {
			if alias := strings.ToLower(machine.Alias); domain != "" && names.Owner[alias] == machine.MachineID {
				for _, name := range machine.BlockedServices {
					blocked[strings.ToLower(name)+"."+alias+"."+domain] = true
				}
			}
		}
		lan.SetRefused(offline, blocked)
		return changed
	}, rule.Nodes
}
