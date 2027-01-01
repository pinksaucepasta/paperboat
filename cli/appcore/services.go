//go:build linux

package appcore

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// Published LAN hosts work in every app on the device: each has the laptop's 127.100.128.x address as 100.127.128.x,
// and its name (<service>.<machine> or just <service>, or <address>.<machine> in a published subnet) resolves to it. A connection there
// goes to the same port of the host through the publishing machine (lanroute.Router.OpenService), which checks it again.

// lanHost is one published host: a host service, or a host of a published subnet (id is then its lanroute.HostID).
type lanHost struct {
	id     string
	name   string // <service>.<machine>.<domain> or <service>.<domain>; empty while that means two
	ports  string // known ports; any port can be tried
	online bool
	web    bool // the gateway serves its name (host services, as on a laptop)
}

// serviceAddress maps a service's 127.100.128.x address to the device's 100.127.128.x.
func serviceAddress(assigned string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(assigned)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, false
	}
	b := addr.As4()
	if b[0] != 127 || b[1] != 100 || !machineloopback.ServiceHost(addr) {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{100, 127, b[2], b[3]}), true
}

// servedHosts are the hosts of the listing by address and by name. An address two workspaces both gave out stays with
// the first one listed, as on a laptop.
func servedHosts(machines []api.UserMachine, services []api.MachineServicesMachine, owner map[string]string, serviceNames map[string][]string, domain string) (map[netip.Addr]lanHost, map[string]netip.Addr) {
	online := map[string]bool{}
	for _, m := range machines {
		online[m.ID] = m.Online && m.State == "online" && m.NetworkApproved
	}
	hosts, names := map[netip.Addr]lanHost{}, map[string]netip.Addr{}
	for _, machine := range services {
		alias := strings.ToLower(machine.Alias)
		add := func(id string, called []string, address, ports string, web bool) {
			addr, ok := serviceAddress(address)
			if _, taken := hosts[addr]; !ok || taken {
				return
			}
			host := lanHost{id: id, ports: ports, online: online[machine.MachineID], web: web}
			if domain == "" {
				called = nil
			}
			for _, name := range called {
				names[name+"."+domain] = addr
			}
			if domain != "" && owner[alias] == machine.MachineID { // its Paperboat address under its machine, for ssh
				names[address+"."+alias+"."+domain] = addr
			}
			if len(called) > 0 {
				host.name = called[0] + "." + domain
			}
			hosts[addr] = host
		}
		for _, service := range machine.LANServices {
			if service.Kind == wire.KindHost {
				add(service.ID, serviceNames[service.ID], service.Address, string(service.Ports), true)
			}
		}
		for _, service := range machine.LANServices {
			for _, host := range service.Hosts {
				if ip, err := netip.ParseAddr(host.IP); err == nil && service.Kind == wire.KindSubnet {
					var called []string
					if owner[alias] == machine.MachineID {
						called = []string{lanaddr.HostLabels(ip) + "." + alias}
					}
					add(lanroute.HostID(service.ID, host.Address), called, host.Address, string(host.Ports), false)
				}
			}
		}
	}
	return hosts, names
}

func (i *inventory) lanAt(addr netip.Addr) (lanHost, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	host, ok := i.lanHosts[addr]
	return host, ok
}

func (i *inventory) lanNamed(name string) (netip.Addr, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	addr, ok := i.lanNames[name]
	return addr, ok
}

func (i *inventory) snapshot() ([]api.UserMachine, []api.MachineServicesMachine, string) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.machines, i.services, i.domain
}

func (i *inventory) lanServices() []lanroute.Service {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.lan
}

// useSubnetHost gives a host of a published subnet its address the first time its name is asked for.
func (c *Core) useSubnetHost(ctx context.Context, ip netip.Addr, alias string) (netip.Addr, bool) {
	name := lanaddr.HostLabels(ip) + "." + alias + "." + c.inventory.localDomain()
	router := lanroute.NewRouter(nil)
	router.SetServices(c.inventory.lanServices())
	target, err := router.Resolve(name, 1) // the most specific published subnet that holds it
	if err != nil {
		return netip.Addr{}, false
	}
	s, err := c.currentSession()
	if err != nil {
		return netip.Addr{}, false
	}
	client, _, err := c.scopedClient(s)
	if err != nil {
		return netip.Addr{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := client.AddSubnetHost(ctx, target.ServiceID, ip.String()); err != nil {
		return netip.Addr{}, false
	}
	if _, _, err := c.refreshInventory(ctx); err != nil {
		return netip.Addr{}, false
	}
	return c.inventory.lanNamed(name)
}

// wakeService asks the publishing machine to wake a published host. The server decides who may, and says so when it
// has no hardware address to wake.
func (c *Core) wakeService(a arguments) (any, error) {
	id := a.str("serviceId")
	if id == "" {
		return nil, failure("invalid_request", "This service cannot be woken. Update the app.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if err := client.WakeService(ctx, id); err != nil {
		var refused *api.APIError
		if errors.As(err, &refused) && (refused.Code == "machine_offline" || refused.Code == "no_mac") {
			return nil, failure(refused.Code, "Paperboat could not wake it.", err) // the app says it with the names
		}
		return nil, apiFailure("Paperboat could not wake it", err)
	}
	return nil, nil
}

// servicesList is the Services list of a machine's page as the console shows it (console services-view.tsx): the
// published services of GET /v1/services?machine_id=, under the names this device shows, and after them the machine
// itself when it is offered as an exit node.
func (c *Core) servicesList(a arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	machineID := a.str("machineId")
	services, err := client.ListServices(ctx, machineID)
	if err != nil {
		return nil, apiFailure("Paperboat could not load the services", err)
	}
	machines, listings, _ := c.inventory.snapshot()
	var machine api.UserMachine
	for _, m := range machines {
		if m.ID == machineID {
			machine = m
		}
	}
	names := c.inventory.endings()
	rows := []map[string]any{}
	for _, service := range services {
		rows = append(rows, serviceRow(service, machine, listings, names))
	}
	if w, _ := s.selected(); machine.ExitOfferedIn(cmp.Or(w.ID, "personal")) {
		command := "pb exit use " + machine.Alias
		if w.Kind == "team" {
			command += " --workspace " + w.ID
		}
		rows = append(rows, map[string]any{"id": "exit:" + machine.ID, "kind": "exit", "name": machine.Alias, "command": command})
	}
	return map[string]any{"items": rows}, done()
}

// serviceRow is one published service. A machine's own port is reached at the machine's address; a host has one of its
// own, and a published subnet lists the devices that have one.
func serviceRow(s api.Service, machine api.UserMachine, listings []api.MachineServicesMachine, names sshnames.Endings) map[string]any {
	row := map[string]any{
		"id": s.ID, "name": s.Name, "kind": s.Kind, "host": strings.Replace(names.BrowserHost(s.FQDN), ".*.", ".<any machine>.", 1),
		"target": s.Target, "ports": string(s.Ports), "portsChecking": s.PortsChecking, "hostCount": s.HostCount, "mac": s.MAC,
		"noAccess": s.Scope != wire.ScopeAllMachines && !s.ReachableByYou, "everyMachine": s.Scope == wire.ScopeAllMachines,
	}
	if s.Wake != nil {
		row["wakeState"], row["wakeError"] = s.Wake.State, s.Wake.Error
	}
	switch {
	case s.Kind == wire.KindPort:
		port := strconv.Itoa(s.Port)
		row["ports"] = port
		if addr, ok := deviceAddress(machine.AssignedIP); ok {
			row["address"], row["localAddress"] = addr.String()+":"+port, machine.AssignedIP+":"+port
		}
	case s.Kind == wire.KindHost:
		if addr, ok := serviceAddress(s.Address); ok {
			row["address"], row["localAddress"] = addr.String(), s.Address
		}
	case s.Kind == wire.KindHostPort: // by its name only
		row["ports"] = strconv.Itoa(s.Port)
	default:
		row["devices"] = subnetDevices(s.ID, listings, names)
	}
	return row
}

// subnetDevices are the hosts of the published subnet id that have an address, from the last listing.
func subnetDevices(id string, listings []api.MachineServicesMachine, names sshnames.Endings) []map[string]any {
	devices := []map[string]any{}
	for _, listing := range listings {
		for _, service := range listing.LANServices {
			if service.ID != id {
				continue
			}
			for _, h := range service.Hosts {
				device := map[string]any{"name": h.Name, "kind": wire.KindHost, "target": h.IP, "ports": string(h.Ports)}
				if addr, ok := serviceAddress(h.Address); ok {
					device["address"], device["localAddress"] = addr.String(), h.Address
					if ip, err := netip.ParseAddr(h.IP); err == nil {
						device["host"] = names.BrowserHost(lanaddr.HostLabels(ip) + "." + strings.ToLower(listing.Alias) + "." + names.Canonical())
					}
				}
				devices = append(devices, device)
			}
			return devices
		}
	}
	return devices
}
