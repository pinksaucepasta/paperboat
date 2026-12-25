//go:build linux

package mobile

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Published LAN hosts work in every app on the device: each has the laptop's 127.100.128.x address as 100.127.128.x,
// and its name (<service>.<machine>, or <address>.<machine> in a published subnet) resolves to it. A connection there
// goes to the same port of the host through the publishing machine (lanroute.Router.OpenService), which checks it again.

// lanHost is one published host: a host service, or a host of a published subnet (id is then its lanroute.HostID).
type lanHost struct {
	id     string
	name   string // <service>.<machine>.<domain>; empty while the machine's name means two machines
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
func servedHosts(machines []api.UserMachine, services []api.MachineServicesMachine, owner map[string]string, domain string) (map[netip.Addr]lanHost, map[string]netip.Addr) {
	online := map[string]bool{}
	for _, m := range machines {
		online[m.ID] = m.Online && m.State == "online" && m.NetworkApproved
	}
	hosts, names := map[netip.Addr]lanHost{}, map[string]netip.Addr{}
	for _, machine := range services {
		alias := strings.ToLower(machine.Alias)
		add := func(id, label, address, ports string, web bool) {
			addr, ok := serviceAddress(address)
			if _, taken := hosts[addr]; !ok || taken {
				return
			}
			host := lanHost{id: id, ports: ports, online: online[machine.MachineID], web: web}
			if domain != "" && owner[alias] == machine.MachineID {
				host.name = label + "." + alias + "." + domain
				names[host.name] = addr
			}
			hosts[addr] = host
		}
		for _, service := range machine.LANServices {
			if service.Kind == wire.KindHost {
				add(service.ID, strings.ToLower(service.Name), service.Address, service.Ports, true)
			}
		}
		for _, service := range machine.LANServices {
			for _, host := range service.Hosts {
				if ip, err := netip.ParseAddr(host.IP); err == nil && service.Kind == wire.KindSubnet {
					add(lanroute.HostID(service.ID, ip), lanaddr.HostLabels(ip), host.Address, host.Ports, false)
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

// lanRows are each machine's published hosts and subnets as the app shows them.
func (i *inventory) lanRows() map[string][]map[string]any {
	i.mu.RLock()
	defer i.mu.RUnlock()
	rows := map[string][]map[string]any{}
	row := func(name, address, target, ports string) map[string]any {
		out := map[string]any{"name": name, "target": target, "ports": ports}
		if addr, ok := serviceAddress(address); ok {
			out["address"], out["localAddress"], out["host"] = addr.String(), address, i.names.BrowserHost(i.lanHosts[addr].name)
		}
		return out
	}
	for _, machine := range i.services {
		for _, service := range machine.LANServices {
			out := row(service.Name, service.Address, service.Target, service.Ports)
			out["id"], out["kind"] = service.ID, service.Kind
			if service.Kind == wire.KindSubnet {
				hosts := make([]map[string]any, 0, len(service.Hosts))
				for _, h := range service.Hosts {
					hosts = append(hosts, row(h.Name, h.Address, h.IP, h.Ports))
				}
				out["hosts"] = hosts
			}
			rows[machine.MachineID] = append(rows[machine.MachineID], out)
		}
	}
	return rows
}

// appRows are each machine's published ports that have a name (<name>.<machine>.<domain>), listening yet or not.
func (i *inventory) appRows() map[string][]map[string]any {
	i.mu.RLock()
	defer i.mu.RUnlock()
	rows := map[string][]map[string]any{}
	if i.domain == "" {
		return rows
	}
	for _, machine := range i.services {
		for _, n := range machine.PortNames {
			host := i.names.BrowserHost(n.Name + "." + strings.ToLower(machine.Alias) + "." + i.domain)
			rows[machine.MachineID] = append(rows[machine.MachineID], map[string]any{"name": n.Name, "port": n.Port, "host": host})
		}
	}
	return rows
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

// wakeStatus is what the console's Wake section shows for each host a machine publishes: its network card ("" until
// the machine has seen it on) and what became of the last wake.
func (c *Core) wakeStatus(a arguments) (any, error) {
	client, ctx, cancel, done, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	services, err := client.ListServices(ctx, a.str("machineId"))
	if err != nil {
		return nil, apiFailure("Paperboat could not check Wake-on-LAN", err)
	}
	rows := []map[string]any{}
	for _, s := range services {
		if s.Kind != wire.KindHost {
			continue
		}
		row := map[string]any{"id": s.ID, "mac": s.MAC}
		if s.Wake != nil {
			row["state"], row["error"] = s.Wake.State, s.Wake.Error
		}
		rows = append(rows, row)
	}
	return map[string]any{"items": rows}, done()
}
