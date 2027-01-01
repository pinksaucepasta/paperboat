//go:build linux

package appcore

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/devicetype"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The device's VPN shows machine slot 127.100.x.y as 100.127.x.y (same x.y), so an address read on a laptop is easy
// to translate. 100.127.0.1 is the device's gateway and DNS server (the laptop's 127.100.0.1). Slots are leased per
// account by the server (server/internal/machineaddress/address.go:12-14, slots 257..32766).
var (
	vpnPrefix  = netip.MustParsePrefix("100.127.0.0/16")
	vpnGateway = netip.MustParseAddr("100.127.0.1")
)

// deviceAddress maps a server-leased 127.100.x.y slot to 100.127.x.y; ok is false for anything else.
func deviceAddress(assigned string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(assigned)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, false
	}
	b := addr.As4()
	if b[0] != 127 || b[1] != 100 || b[2] == 0 || b[2] > 127 || b[3] == 0 || b[3] == 255 {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{100, 127, b[2], b[3]}), true
}

// inventory is the last machine list, read by the VPN to map addresses and names to machines.
type inventory struct {
	mu        sync.RWMutex
	byAddress map[netip.Addr]api.UserMachine
	byAlias   map[string]api.UserMachine
	machines  []api.UserMachine
	services  []api.MachineServicesMachine     // the last listing, kept when a later one fails
	routes    map[string]splitdns.BrowserRoute // the gateway's published services, as the laptop's
	lan       []lanroute.Service               // published LAN hosts and subnets, as the laptop's route table
	listed    lanroute.Listed                  // the short names each machine was last listed with
	away      *lanroute.Router                 // why a name of an offline machine has no route
	lanHosts  map[netip.Addr]lanHost           // the hosts that have an address (services.go)
	lanNames  map[string]netip.Addr            // their names, with the domain
	owner     map[string]string                // the machine each local name means, service machines included
	domain    string
	names     sshnames.Endings  // the domain, and the others for the machines they name (domains.go)
	refused   string            // the domain the server uses and this device does not (machineNames)
	checked   *sshnames.Checker // the network's checker that answered for names
	loaded    time.Time
	scope     uint64 // the workspace generation this listing belongs to
}

// set takes a listing read under workspace generation scope. One read before a later switch is dropped, so a refresh
// that raced the switch can never bring back the old workspace's names, addresses or routes.
func (i *inventory) set(scope uint64, machines []api.UserMachine, services []api.MachineServicesMachine, domain string) {
	byAddress := map[netip.Addr]api.UserMachine{}
	byAlias := map[string]api.UserMachine{}
	ambiguous := map[string]bool{}
	for _, m := range machines {
		if m.State == "revoked" || m.State == "deleted" {
			continue
		}
		if addr, ok := deviceAddress(m.AssignedIP); ok {
			byAddress[addr] = m
		}
		// Team and shared machines may share a name with one of yours: a name that means two machines answers for
		// neither (DNS, gateway, certificates), so it can never quietly lead to the wrong machine. Addresses stay exact.
		alias := strings.ToLower(m.Alias)
		if _, taken := byAlias[alias]; taken || ambiguous[alias] {
			delete(byAlias, alias)
			ambiguous[alias] = true
			continue
		}
		byAlias[alias] = m
	}
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	owner := map[string]string{}
	for alias, m := range byAlias {
		owner[alias] = m.ID
	}
	// A machine only a service is allowed on is no machine of this list: just the service answers, as on a computer.
	serviceMachines := lanroute.ServiceMachines(machines, services)
	owner = lanroute.NameServiceMachines(owner, ambiguous, serviceMachines)
	named := maps.Clone(byAlias)
	for _, m := range serviceMachines {
		if alias := strings.ToLower(m.Alias); owner[alias] == m.ID {
			named[alias] = m
		}
	}
	serviceNames := lanroute.Names(services, owner, ambiguous) // the listing is the selected workspace's
	short := lanroute.ShortNames(services, serviceNames, owner, ambiguous)
	routes := browserRoutes(named, services, serviceNames, short, domain)
	lan := lanroute.FromSnapshot(services, owner, serviceNames, domain)
	lanHosts, lanNames := servedHosts(slices.Concat(machines, serviceMachines), services, owner, serviceNames, domain)
	i.mu.Lock()
	defer i.mu.Unlock()
	if scope < i.scope {
		return
	}
	i.byAddress, i.byAlias, i.services, i.routes, i.domain, i.loaded, i.scope = byAddress, byAlias, services, routes, domain, time.Now(), scope
	i.machines, i.lan, i.lanHosts, i.lanNames, i.owner = machines, lan, lanHosts, lanNames, owner
	if i.listed == nil {
		i.listed, i.away = lanroute.Listed{}, lanroute.NewRouter(nil)
	}
	offline, away := lanroute.Offline(i.listed, machines, services, shortNames, owner, ambiguous, "", domain)
	i.away.SetRefused(offline, away, nil)
	if i.names.Canonical() != domain {
		i.names, _ = sshnames.New(domain, []string{domain}) // no names without a domain
	}
}

// clear empties the machines, names and routes for a new generation (scope): until its listing arrives nothing
// resolves, rather than the old workspace's or account's machines. An older scope than the current one changes nothing,
// so a listing read under it can never be accepted again. A switch keeps the deployment's domain; sign-out,
// which also unpins it, drops it (keepDomain false).
func (i *inventory) clear(scope uint64, keepDomain bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if scope < i.scope { // a generation never goes back: a later clear (sign-out racing a switch) already ran
		return
	}
	i.byAddress, i.byAlias, i.services, i.routes, i.loaded, i.scope = nil, nil, nil, map[string]splitdns.BrowserRoute{}, time.Now(), scope
	i.machines, i.lan, i.lanHosts, i.lanNames, i.owner = nil, nil, nil, nil, nil
	i.listed, i.away = nil, nil
	i.refused = ""
	i.names = i.names.Without(func(string) bool { return true }) // the others were the old workspace's
	if !keepDomain {
		i.domain, i.names = "", sshnames.Endings{}
	}
}

// shortNames are the names of a machine's published apps and devices that stand alone.
func shortNames(machine api.MachineServicesMachine) []string {
	var short []string
	for _, port := range machine.TopLevelNames {
		short = append(short, port.Name)
	}
	for _, service := range machine.LANServices {
		for _, name := range service.Names {
			if !strings.Contains(name, ".") {
				short = append(short, strings.ToLower(name))
			}
		}
	}
	return short
}

// keptShortNames are the short names the offline ones of machines were last listed with: under the workspace's own
// domains they are names too.
func (i *inventory) keptShortNames(machines []api.UserMachine) []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	var names []string
	for _, m := range machines {
		if !m.Online {
			names = append(names, i.listed[[2]string{"", m.ID}]...)
		}
	}
	return names
}

// offlineName is why name, which has no route, is one of a machine that is offline; else nil.
func (i *inventory) offlineName(name string) *lanroute.Refusal {
	i.mu.RLock()
	router := i.away
	i.mu.RUnlock()
	if router == nil {
		return nil
	}
	_, err := router.Resolve(name, 0)
	var refusal *lanroute.Refusal
	if errors.As(err, &refusal) && errors.Is(refusal.Err, lanroute.ErrOffline) {
		return refusal
	}
	return nil
}

// browserRoutes names each online machine's published ports as the laptop gateway does
// (cli/internal/daemoncmd/coordinator_routes.go): <port>.<machine>, the port's names <name>.<machine>, and the
// front desk *.<machine> for any other name, a LAN host's names (lanroute.Names) and a port's short one (<name>.<domain>, one of
// lanroute.ShortNames). Like the laptop
// it skips unapproved machines and expired listings, keeps a name's first route, and bounds the table (machineguard.MaxBrowserAliases).
func browserRoutes(byAlias map[string]api.UserMachine, services []api.MachineServicesMachine, names map[string][]string, short []string, domain string) map[string]splitdns.BrowserRoute {
	routes := map[string]splitdns.BrowserRoute{}
	if domain == "" {
		return routes
	}
	listed := map[string]api.MachineServicesMachine{}
	for _, s := range services {
		if s.ExpiresAt.After(serverclock.Now()) {
			listed[s.MachineID] = s
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(byAlias)) { // sorted: the same routes survive the bound every time
		m := byAlias[alias]
		service, found := listed[m.ID]
		addr, addressed := deviceAddress(m.AssignedIP)
		if !found || !m.Online || m.State != "online" || !m.NetworkApproved ||
			service.InstallationGeneration != int64(m.InstallationGeneration) {
			continue
		}
		if !addressed {
			service.Services = nil // its ports are reached by its address; its services have their own
		}
		frontDesk := service.FrontDesk()
		for _, published := range service.Services {
			port := published.Port
			name, err := splitdns.BrowserHostname(alias, port, domain)
			if _, exists := routes[name]; err != nil || exists || len(routes) >= maxBrowserRoutes {
				continue
			}
			route := splitdns.BrowserRoute{Address: addr, Port: port, MachineID: m.ID, HTTPS: port == 443}
			routes[name] = route
			if port == frontDesk.Port {
				if pattern, err := splitdns.BrowserWildcardPattern(alias, domain); err == nil {
					desk := route
					desk.HTTPS = frontDesk.Scheme == "https"
					routes[pattern] = desk
				}
			}
			for _, named := range service.TopLevelNames {
				host := named.Name + "." + domain
				if _, exists := routes[host]; named.Port == port && slices.Contains(short, named.Name) && !exists && len(routes) < maxBrowserRoutes {
					routes[host] = route
				}
			}
			for _, named := range service.PortNames {
				host := named.Name + "." + alias + "." + domain
				_, label, err := splitdns.ParseBrowserHostname(host, domain)
				if _, exists := routes[host]; named.Port == port && err == nil && label != "" && !splitdns.NumericBrowserLabel(label) &&
					!exists && len(routes) < maxBrowserRoutes {
					routes[host] = route
				}
			}
		}
		for _, lan := range service.LANServices {
			for _, name := range names[lan.ID] {
				host := name + "." + domain
				if _, exists := routes[host]; lan.Kind == wire.KindSubnet || exists || len(routes) >= maxBrowserRoutes {
					continue
				}
				port := cmp.Or(lan.Port, wire.DefaultWebPort(string(lan.Ports)))
				routes[host] = splitdns.BrowserRoute{Address: splitdns.ServiceDialKey(lan.ID), Port: port, MachineID: m.ID, ServiceID: lan.ID, HTTPS: wire.WebPortTLS(port), OnePort: lan.Port != 0}
			}
		}
	}
	return routes
}

// maxBrowserRoutes bounds the gateway's names as the laptop's (machineguard.MaxBrowserAliases).
const maxBrowserRoutes = 4 * peernetwork.MaxEndpoints

func (i *inventory) lastServices() []api.MachineServicesMachine {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.services
}

// routeSnapshot is the domain and routes of one listing, and when it was taken.
func (i *inventory) routeSnapshot() (string, map[string]splitdns.BrowserRoute, time.Time) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.domain, i.routes, i.loaded
}

func (i *inventory) browserRoutes() map[string]splitdns.BrowserRoute {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.routes
}

// listing is what the gateway's pages show of one machine (splitdns.ProxyConfig.Listing): the server's live listing, or
// just its name when it publishes nothing.
func (i *inventory) listing(alias, machineID string) (api.MachineServicesMachine, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if machineID == "" {
		machineID = i.owner[strings.ToLower(alias)]
	}
	if machineID == "" {
		return api.MachineServicesMachine{}, false
	}
	for _, s := range i.services {
		if s.MachineID == machineID && s.ExpiresAt.After(serverclock.Now()) {
			return s, true
		}
	}
	return api.MachineServicesMachine{MachineID: machineID, Alias: alias}, true
}

func (i *inventory) machineAt(addr netip.Addr) (api.UserMachine, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	m, ok := i.byAddress[addr]
	return m, ok
}

func (i *inventory) machineNamed(alias string) (api.UserMachine, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	m, ok := i.byAlias[strings.ToLower(alias)]
	return m, ok
}

// pageHost is the name the gateway shows addr's machine page under (<alias>.<domain>), "" when the machine has none
// (no domain yet, or a name that means two machines).
func (i *inventory) pageHost(addr netip.Addr) string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	m, ok := i.byAddress[addr]
	alias := strings.ToLower(m.Alias)
	if named, unique := i.byAlias[alias]; !ok || !unique || named.ID != m.ID || i.domain == "" {
		return ""
	}
	return alias + "." + i.domain
}

// announces says whether the machine's live listing names port; known is false when there is no live listing for it.
func (i *inventory) announces(machineID string, port int) (listed, known bool) {
	return i.lists(machineID, port, func(s api.MachineServicesMachine) []api.MachineServicePort { return s.Services })
}

// announcesUDP is announces for a UDP port.
func (i *inventory) announcesUDP(machineID string, port int) (listed, known bool) {
	return i.lists(machineID, port, func(s api.MachineServicesMachine) []api.MachineServicePort { return s.UDPServices })
}

func (i *inventory) lists(machineID string, port int, ports func(api.MachineServicesMachine) []api.MachineServicePort) (listed, known bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	for _, s := range i.services {
		if s.MachineID == machineID && s.ExpiresAt.After(serverclock.Now()) {
			return slices.ContainsFunc(ports(s), func(p api.MachineServicePort) bool { return p.Port == port }), true
		}
	}
	return false, false
}

func (i *inventory) localDomain() string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.domain
}

func (c *Core) listMachines(arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	w, scope := s.selected()
	machines, domain, err := c.refreshInventory(c.lifetime)
	if err != nil {
		return nil, err
	}
	if err := c.stillCurrent(s, scope); err != nil { // signed out or switched meanwhile: not this selection's rows
		return nil, err
	}
	out := make([]map[string]any, 0, len(machines))
	names := shownNames{c.inventory.endings()}
	for _, m := range machines {
		if m.State == "deleted" {
			continue
		}
		if m.Phone != nil {
			out = append(out, phoneRow(m, s.profile.MachineID))
			continue
		}
		row := machineRow(m, domain, s.profile.Account.ID)
		names.show(row)
		out = append(out, row)
	}
	result := map[string]any{"machines": out, "workspace": w.ID}
	if shown := c.inventory.endings().ShownDomain(); shown != "" {
		result["localDomain"] = shown
	}
	if refused := c.inventory.refusedDomain(); refused != "" {
		result["refusedDomain"] = refused
	}
	return result, nil
}

// setDeviceType sets the icon a person chose for a machine (a shared/devicetype id), or "" for Automatic (the
// machine's detected type). The server decides who may and refuses the rest with its own sentence.
func (c *Core) setDeviceType(a arguments) (any, error) {
	machineID, deviceType := a.str("machineId"), a.str("deviceType")
	if machineID == "" || deviceType != "" && !devicetype.Valid(deviceType) {
		return nil, failure("invalid_request", "This icon cannot be set. Update the app.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	if _, err := client.SetUserMachineDeviceType(ctx, machineID, deviceType); err != nil {
		return nil, apiFailure("Paperboat could not change this machine's icon", err)
	}
	return nil, nil
}

// renameMachine names a machine as the console does (console/components/machine-edit.tsx): the same request, with the
// typed name made a valid one ("Zoë's Mac" is zoes-mac), or as typed for a phone, which has no address. The server decides who may, and refuses a reserved or taken name.
func (c *Core) renameMachine(a arguments) (any, error) {
	machineID, typed := a.str("machineId"), a.str("name")
	if machineID == "" || typed == "" {
		return nil, failure("invalid_request", "A machine needs a name.", nil)
	}
	client, ctx, cancel, _, err := c.listClient()
	if err != nil {
		return nil, err
	}
	defer cancel()
	rename := client.RenameUserMachine
	if phone, _ := a["phone"].(bool); phone {
		rename = client.RenamePhone
	}
	m, err := rename(ctx, machineID, typed)
	var refused *api.APIError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "invalid_machine_name":
			return nil, failure("invalid_request", "“"+typed+"” cannot be a machine name. Choose another with letters or digits.", err)
		case "machine_name_conflict":
			return nil, failure("refused", cmp.Or(refused.ServerMessage, "This name is already used in this workspace. Choose another name."), err)
		}
	}
	if err != nil {
		return nil, apiFailure("Paperboat could not rename this machine", err)
	}
	return map[string]any{"name": m.Alias}, nil
}

// receivesNow is whether files sent to m go there at once, not to storage or a machine that keeps them.
func receivesNow(m api.UserMachine) bool {
	return m.Online && m.State == "online" && m.Capabilities.FileReceive.Configured && m.Capabilities.FileReceive.Observed
}

// phoneRow is a phone of the account as the app shows it; own is this phone's machine id.
func phoneRow(m api.UserMachine, own string) map[string]any {
	row := map[string]any{
		"id": m.ID, "alias": m.Alias, "online": m.Online, "state": m.State, "platform": m.Platform,
		"deviceType": m.DeviceType, "deviceTypeDetected": m.DeviceTypeDetected, "deviceTypeOverride": m.DeviceTypeOverride,
		"canManage": m.CanManage, "canMaintain": m.CanMaintain, "version": m.Phone.AppVersion, "tags": m.Tags,
		"phone": map[string]any{"own": m.ID == own, "model": m.Phone.Model, "osVersion": m.Phone.OSVersion},
	}
	if m.LastSeenAt != nil {
		row["lastSeenAt"] = m.LastSeenAt.UTC().Format(time.RFC3339)
	}
	return row
}

// sharedWithYou is the console's machineOwner "shared" (console/lib/api.ts: machineOwner): not owned by a
// team and owned by another account than the signed-in one (me). The server's own shared field only means
// "is in some team", so a person's own machine shared into a team is not shared with them.
func sharedWithYou(m api.UserMachine, me string) bool {
	return m.OwnerTeamID == "" && m.OwnerAccount != "" && me != "" && m.OwnerAccount != me
}

// machineRow is one computer as the app shows it, with its published ports as the gateway names them.
func machineRow(m api.UserMachine, domain string, me string) map[string]any {
	row := map[string]any{
		"id": m.ID, "alias": m.Alias, "online": m.Online, "state": m.State, "platform": m.Platform, "ownerAccount": m.OwnerAccount,
		// As the console decides (console/components/terminal/new-terminal.tsx:16 canHostTerminal and
		// components/files/file-dialogs.tsx:20): the machine is online and runs the host that serves it.
		"canTerminal": m.Online && m.State == "online" && m.Capabilities.TerminalHost.Configured &&
			m.Capabilities.TerminalHost.Observed && !m.PolicyOff("terminal"),
		"canReceiveFiles": receivesNow(m) && !m.PolicyOff("files"),
		// A link's files are sent there and served by a tunnel of the person who makes it (console share-dialog.tsx destinationsOf).
		// On a team's machine that takes managing it: only then does the server share its Inbox.
		"canShare": receivesNow(m) && !m.PolicyOff("files") && !sharedWithYou(m, me) && (m.OwnerTeamID == "" || m.CanManage && !m.PolicyOff("tunnel_manage")) && m.Capabilities.TunnelHost.Configured && m.Capabilities.TunnelHost.Observed,
		// Offline or starting, but files can wait for it, as the console decides (components/files/file-dialogs.tsx usable).
		"canReceiveLater": !receivesNow(m) && m.State != "revoked" && m.State != "disconnected" && m.Capabilities.FileReceive.Configured && !m.PolicyOff("files"),
		"terminalBlocked": blocked(m, m.Capabilities.TerminalHost, "terminal"),
		"filesBlocked":    blocked(m, m.Capabilities.FileReceive, "files"),
		"canManage":       m.CanManage,
		"canMaintain":     m.CanMaintain,
		"tags":            m.Tags,
		"teamOwned":       m.OwnerTeamID != "",
		"deviceType":      m.DeviceType, "deviceTypeDetected": m.DeviceTypeDetected, "deviceTypeOverride": m.DeviceTypeOverride,
	}
	if addr, ok := deviceAddress(m.AssignedIP); ok {
		row["address"], row["localAddress"] = addr.String(), m.AssignedIP
	}
	if domain != "" {
		row["dnsName"] = strings.ToLower(m.Alias) + "." + domain
	}
	return row
}

// blocked says why an action is unavailable on a machine, so the app can name the fix: "" (available), "offline",
// "not_allowed" (the access rules turn it off, for this person or for everybody, which is what Configured says: an owner
// or admin changes them in the console) or "starting" (Paperboat has just started there and has not reported it yet).
func blocked(m api.UserMachine, capability api.MachineCapability, action string) string {
	switch {
	case !m.Online || m.State != "online":
		return "offline"
	case m.PolicyOff(action) || !capability.Configured:
		return "not_allowed"
	case !capability.Observed:
		return "starting"
	}
	return ""
}

// refreshInventory reads the account's machines, phones included and in the server's order, and the deployment's local-access domain (server discovery, never a
// built-in domain) and updates the VPN's view of them.
func (c *Core) refreshInventory(parent context.Context) ([]api.UserMachine, string, error) {
	machines, domain, _, err := c.loadInventory(parent)
	return machines, domain, err
}

// loadInventory is refreshInventory that also returns a failed services read (whose last listing it kept), for the
// VPN's port decisions, which must not take a stale listing for a fresh one.
func (c *Core) loadInventory(parent context.Context) ([]api.UserMachine, string, error, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, "", nil, err
	}
	client, scope, err := c.scopedClient(s)
	if err != nil {
		return nil, "", nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	machines, err := client.ListMachines(ctx, nil)
	if err != nil {
		return nil, "", nil, apiFailure("Paperboat could not load your machines", err)
	}
	domain := c.pinnedDomain()
	if domain == "" {
		if configuration, err := client.ClientConfiguration(ctx); err == nil {
			domain = c.pinDomain(s, configuration.LocalAccessBaseDomain)
		}
	}
	workspace := cmp.Or(client.Workspace(), "personal")
	var names sshnames.Endings
	var refused string
	var checked *sshnames.Checker
	var wait sync.WaitGroup
	listServices := sync.OnceValues(func() ([]api.MachineServicesMachine, error) { return client.MachineServices(ctx) })
	wait.Go(func() {
		names, refused, checked = c.machineNames(ctx, s, workspace, domain, func() []string {
			services, _ := listServices()
			return append(localNames(machines, lanroute.InWorkspace(services, workspace)), c.inventory.keptShortNames(machines)...)
		})
	})
	// The gateway's names and pages; without them machines still list and connect by address.
	services, servicesErr := listServices()
	wait.Wait()
	if servicesErr != nil {
		c.report("machine_services", servicesErr)
		services = c.inventory.lastServices() // a failed listing keeps the names that worked until now
	}
	// Only the selected workspace is on this device: another one's services could carry its names and addresses.
	services = lanroute.InWorkspace(services, workspace)
	// A phone hosts nothing: it has no name, address or route here.
	computers := slices.DeleteFunc(slices.Clone(machines), func(m api.UserMachine) bool { return m.Phone != nil })
	c.inventory.set(scope, computers, services, domain)
	c.inventory.setNames(scope, names, refused, checked)
	c.exitChanged()
	return machines, domain, servicesErr, nil
}

// The local-access domain decides which names the device answers itself and what its local CA may sign, so it is
// validated (splitdns.NormalizeBrowserDomain: a private suffix, never a public one) and pinned at first use: a later
// discovery answer cannot move the device's DNS or CA to another domain. Sign-out clears the pin.
func (c *Core) domainFile() string { return filepath.Join(slotDir(c.dataDir, c.slot), "local-domain") }

func (c *Core) pinnedDomain() string {
	raw, err := os.ReadFile(c.domainFile())
	if err != nil {
		return ""
	}
	domain, err := splitdns.NormalizeBrowserDomain(strings.TrimSpace(string(raw)))
	if err != nil {
		return ""
	}
	return domain
}

// pinDomain pins raw for s, only while s is signed in (under filesMu, as sign-out's removal): a refresh still in
// flight at sign-out cannot pin its server's domain for whoever signs in next.
func (c *Core) pinDomain(s *session, raw string) string {
	domain, err := splitdns.NormalizeBrowserDomain(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if err != nil || !c.domainAllowed(domain) {
		return ""
	}
	c.filesMu.Lock()
	defer c.filesMu.Unlock()
	if !c.signedIn(s) {
		return ""
	}
	if err := os.WriteFile(c.domainFile(), []byte(domain+"\n"), 0o600); err != nil {
		return ""
	}
	return domain
}

// apiFailure turns a server or network error into a sentence for the screen. Server codes never reach the user; a
// 4xx carries the server's own sentence (api.APIError.Message), which is already written for people.
func apiFailure(step string, err error) error {
	if refused := versionFailure(step, err); refused != nil {
		return refused
	}
	var refused *api.APIError
	if !errors.As(err, &refused) {
		var undecodable *api.ResponseDecodeError
		if errors.As(err, &undecodable) || errors.Is(err, api.ErrTunnelLeaseInvalid) || errors.Is(err, api.ErrUnsafeTunnelResponse) {
			return failure("server", step+". The server's answer was not valid; try again, and update the app if it repeats.", err)
		}
		return failure("network", step+". Check the connection and try again.", err)
	}
	u := serverFailure(step, refused, err).(*userError)
	switch u.code {
	case "forbidden", "refused", "server": // the server records these under its reference; the other outcomes are the user's
		u.reference = refused.SupportReference
	}
	return u
}

func serverFailure(step string, refused *api.APIError, err error) error {
	switch {
	case refused.Status == 401:
		return failure("signed_out", "This phone was signed out of Paperboat. Sign in again.", err)
	case refused.Status == 403:
		return failure("forbidden", step+": "+refusalText(refused), err)
	case refused.Code == serverfeature.MissingCode:
		return failure("not_on_this_server", step+". This Paperboat server does not have this.", err)
	case refused.Status == 404:
		return failure("not_found", step+". It was removed or renamed; refresh and try again.", err)
	case refused.Status == 429 || refused.Status == 503:
		return failure("busy", step+". Paperboat is busy; try again in a minute.", err)
	case refused.Status >= 400 && refused.Status < 500:
		return failure("refused", step+": "+refusalText(refused), err)
	}
	return failure("server", step+". Try again; if it keeps failing, check Status in the console.", err)
}

func refusalText(e *api.APIError) string {
	if text := strings.TrimSpace(e.Message); text != "" {
		return text
	}
	return "Paperboat refused it."
}

// publicURL is an endpoint as the https URL the browser opens (console urlOf), or "" for anything that is not one.
func publicURL(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return ""
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}
