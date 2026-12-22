package lanroute

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// FromSnapshot are the viewer snapshot's LAN services as routes. owner is which machine each lower-cased name means:
// machines that share a name answer for neither, so their services have no name, only an address.
func FromSnapshot(machines []api.MachineServicesMachine, owner map[string]string, domain string) []Service {
	var out []Service
	for _, machine := range machines {
		alias := strings.ToLower(machine.Alias)
		for _, item := range machine.LANServices {
			service := Service{ID: item.ID, MachineID: machine.MachineID, Machine: machine.Alias, Kind: item.Kind, Target: item.Target}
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
