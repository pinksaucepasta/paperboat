package lanroute

import (
	"maps"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// FromSnapshot are the viewer snapshot's LAN services as routes. owner is which machine each lower-cased name means:
// machines that share a name answer for neither, so their services have no name, only an address.
func FromSnapshot(machines []api.MachineServicesMachine, owner map[string]string, domain string) []Service {
	var out []Service
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		for _, item := range machine.LANServices {
			service := Service{ID: item.ID, MachineID: machine.MachineID, Machine: machine.Alias, Kind: item.Kind, Target: item.Target}
			if len(item.Hosts) > 0 {
				service.Hosts = make(map[string]string, len(item.Hosts))
				for _, host := range item.Hosts {
					service.Hosts[host.Address] = host.IP
				}
			}
			if domain != "" && owner[alias] == machine.MachineID {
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

// ServiceMachines are the machines the snapshot lists a LAN service of for this account and machines, its own list, does
// not hold: an access rule gave it that service and nothing else there. Only what the service needs is known of them, an
// ID and a name: they have no address and no ports. The server lists online machines only.
func ServiceMachines(machines []api.UserMachine, services []api.MachineServicesMachine) []api.UserMachine {
	known := make(map[string]bool, len(machines))
	for _, m := range machines {
		known[m.ID] = true
	}
	var out []api.UserMachine
	for _, s := range services {
		if s.MachineID != "" && !known[s.MachineID] && len(s.LANServices) > 0 && s.ExpiresAt.After(serverclock.Now()) {
			known[s.MachineID] = true
			out = append(out, api.UserMachine{ID: s.MachineID, Alias: s.Alias, State: "online", Online: true, NetworkApproved: true,
				InstallationGeneration: s.InstallationGeneration})
		}
	}
	return out
}

// InWorkspace keeps the LAN services workspace lets the account reach; the machines themselves stay.
func InWorkspace(services []api.MachineServicesMachine, workspace string) []api.MachineServicesMachine {
	out := slices.Clone(services)
	for i := range out {
		out[i].LANServices = slices.DeleteFunc(slices.Clone(out[i].LANServices), func(s api.LANService) bool { return !slices.Contains(s.Workspaces, workspace) })
	}
	return out
}

// NameServiceMachines is owner, the names of the selected workspace's machines, with those of its service machines
// added. A listed machine always keeps its name, and one that means two machines answers for neither.
func NameServiceMachines(owner map[string]string, ambiguous map[string]bool, service []api.UserMachine) map[string]string {
	claims := map[string]int{}
	for _, m := range service {
		claims[strings.ToLower(m.Alias)]++
	}
	out := make(map[string]string, len(owner)+len(service))
	maps.Copy(out, owner)
	for _, m := range service {
		alias := strings.ToLower(m.Alias)
		if _, owned := out[alias]; alias != "" && !owned && !ambiguous[alias] && claims[alias] == 1 {
			out[alias] = m.ID
		}
	}
	return out
}
