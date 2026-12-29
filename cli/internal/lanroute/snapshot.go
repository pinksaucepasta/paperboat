package lanroute

import (
	"maps"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// Names are the names that lead to each LAN host of the selected workspace's listing (InWorkspace) on this computer, by
// service ID and without the domain, the one to show first. The server derives them (wire.ServiceNames); here a name has to
// end in its own machine's name, which must mean that machine alone (owner has the names that mean one machine, shared those
// that mean several), or be a short name, where no machine's name counts: a machine somebody shares can have the name of a
// service.
func Names[T any](machines []api.MachineServicesMachine, owner map[string]string, shared map[string]T) map[string][]string {
	free := freeName(machines, owner, shared)
	out, used := map[string][]string{}, map[string]bool{}
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		for _, item := range machine.LANServices {
			for _, name := range item.Names {
				name = strings.ToLower(name)
				labels := strings.Split(name, ".")
				last := labels[len(labels)-1]
				if len(labels) > 1 && last == alias {
					if owner[alias] != machine.MachineID {
						continue
					}
				} else if !free(last) {
					continue
				}
				if used[name] || slices.ContainsFunc(labels, func(label string) bool { return label != alias && !wire.ValidPortName(label) }) {
					continue
				}
				used[name] = true
				out[item.ID] = append(out[item.ID], name)
			}
		}
	}
	return out
}

// freeName reports a name as no machine's, so that it can be a service's short one.
func freeName[T any](machines []api.MachineServicesMachine, owner map[string]string, shared map[string]T) func(string) bool {
	taken := map[string]bool{"gateway": true}
	for _, machine := range machines {
		taken[strings.ToLower(machine.Alias)] = true
	}
	return func(name string) bool {
		_, several := shared[name]
		return !several && !taken[name] && owner[name] == ""
	}
}

// ShortNames are the names of services that stand alone (<name>.<domain>) and lead to one on this computer: those of names,
// and those of the ports of its machines, all from the selected workspace's listing (InWorkspace). Sorted.
func ShortNames[T any](machines []api.MachineServicesMachine, names map[string][]string, owner map[string]string, shared map[string]T) []string {
	free := freeName(machines, owner, shared)
	var short []string
	for _, all := range names {
		for _, name := range all {
			if !strings.Contains(name, ".") {
				short = append(short, name)
			}
		}
	}
	for _, machine := range machines {
		for _, port := range machine.TopLevelNames {
			if owner[strings.ToLower(machine.Alias)] == machine.MachineID && wire.ValidPortName(port.Name) && free(port.Name) {
				short = append(short, port.Name)
			}
		}
	}
	slices.Sort(short)
	return slices.Compact(short)
}

// FromSnapshot are the viewer snapshot's LAN services as routes. owner is which machine each lower-cased name means:
// machines that share a name answer for neither, so their services have no name, only an address. names are Names.
func FromSnapshot(machines []api.MachineServicesMachine, owner map[string]string, names map[string][]string, domain string) []Service {
	var out []Service
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		for _, item := range machine.LANServices {
			service := Service{ID: item.ID, MachineID: machine.MachineID, Machine: machine.Alias, Kind: item.Kind, Target: item.Target}
			if item.Kind == wire.KindHostPort {
				service.Kind, service.Port = wire.KindHost, uint16(item.Port) // its names are the browser's: no Hosts, so SSH and the proxy never take them
			}
			if domain != "" && item.Kind == wire.KindSubnet && owner[alias] == machine.MachineID {
				service.Hosts = []string{alias + "." + domain}
				if len(item.Hosts) > 0 {
					service.LANIPs = make(map[string]string, len(item.Hosts))
					for _, host := range item.Hosts {
						service.LANIPs[host.Address] = host.IP
					}
				}
			}
			if domain != "" && owner[alias] == machine.MachineID {
				service.ByAddress = map[string]string{}
				if item.Address != "" {
					service.ByAddress[item.Address+"."+alias+"."+domain] = item.Target
				}
				for _, host := range item.Hosts {
					service.ByAddress[host.Address+"."+alias+"."+domain] = host.IP
				}
			}
			for _, name := range names[item.ID] {
				if domain != "" && item.Kind == wire.KindHost {
					service.Hosts = append(service.Hosts, name+"."+domain)
					if !strings.Contains(name, ".") {
						service.Short = name
					}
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

// InWorkspace keeps the services, names and front desks of one workspace: the same machine can have others in another, with
// the same names. The machines themselves stay.
func InWorkspace(services []api.MachineServicesMachine, workspace string) []api.MachineServicesMachine {
	out := slices.Clone(services)
	for i := range out {
		out[i].LANServices = slices.DeleteFunc(slices.Clone(out[i].LANServices), func(s api.LANService) bool { return s.Workspace != workspace })
		out[i].PortNames = slices.DeleteFunc(slices.Clone(out[i].PortNames), func(n api.PortName) bool { return n.Workspace != workspace })
		out[i].TopLevelNames = slices.DeleteFunc(slices.Clone(out[i].TopLevelNames), func(n api.PortName) bool { return n.Workspace != workspace })
		out[i].FrontDesks = slices.DeleteFunc(slices.Clone(out[i].FrontDesks), func(d wire.WorkspaceFrontDesk) bool { return d.Workspace != workspace })
		out[i].BlockedServices = slices.DeleteFunc(slices.Clone(out[i].BlockedServices), func(b api.BlockedService) bool { return b.Workspace != workspace })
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
