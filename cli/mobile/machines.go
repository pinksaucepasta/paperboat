package mobile

import (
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
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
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
	services  []api.MachineServicesMachine     // the last listing, kept when a later one fails
	routes    map[string]splitdns.BrowserRoute // the gateway's published services, as the laptop's
	domain    string
	loaded    time.Time
}

func (i *inventory) set(machines []api.UserMachine, services []api.MachineServicesMachine, domain string) {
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
	routes := browserRoutes(byAlias, services, domain)
	i.mu.Lock()
	i.byAddress, i.byAlias, i.services, i.routes, i.domain, i.loaded = byAddress, byAlias, services, routes, domain, time.Now()
	i.mu.Unlock()
}

// browserRoutes names each online machine's published ports as the laptop gateway does
// (cli/internal/daemoncmd/coordinator_routes.go:244-310): <port>.<machine>, the port's names <name>.<machine>, and the
// front desk *.<machine> for any other name. Top-level names (<name>.<domain>) are the laptop's alone. Like the laptop
// it skips unapproved machines and expired listings (coordinator.go:270), keeps a name's first route
// (coordinator_routes.go:301), and bounds the table (machineguard.MaxBrowserAliases).
func browserRoutes(byAlias map[string]api.UserMachine, services []api.MachineServicesMachine, domain string) map[string]splitdns.BrowserRoute {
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
		if !found || !addressed || !m.Online || m.State != "online" || !m.NetworkApproved ||
			service.InstallationGeneration != int64(m.InstallationGeneration) {
			continue
		}
		frontDesk := service.FrontDesk.Port
		if frontDesk == 0 {
			frontDesk = 80
		}
		for _, published := range service.Services {
			port := published.Port
			name, err := splitdns.BrowserHostname(alias, port, domain)
			if _, exists := routes[name]; err != nil || exists || len(routes) >= maxBrowserRoutes {
				continue
			}
			route := splitdns.BrowserRoute{Address: addr, Port: port, MachineID: m.ID, HTTPS: port == 443}
			routes[name] = route
			if port == frontDesk {
				if pattern, err := splitdns.BrowserWildcardPattern(alias, domain); err == nil {
					desk := route
					desk.HTTPS = service.FrontDesk.Scheme == "https" || service.FrontDesk.Scheme == "" && port == 443
					routes[pattern] = desk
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

func (i *inventory) localDomain() string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.domain
}

func (c *Core) listMachines(arguments) (any, error) {
	machines, domain, err := c.refreshInventory(c.lifetime)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(machines))
	routes := c.inventory.browserRoutes()
	for _, m := range machines {
		if m.State == "deleted" {
			continue
		}
		out = append(out, machineRow(m, domain, routes))
	}
	result := map[string]any{"machines": out}
	if domain != "" {
		result["localDomain"] = domain
	}
	return result, nil
}

// machineRow is one machine as the app shows it, with its published ports as the gateway names them.
func machineRow(m api.UserMachine, domain string, routes map[string]splitdns.BrowserRoute) map[string]any {
	row := map[string]any{
		"id": m.ID, "alias": m.Alias, "online": m.Online, "state": m.State, "platform": m.Platform, "shared": m.Shared,
		// As the console decides (console/components/terminal/new-terminal.tsx:16 canHostTerminal and
		// components/files/file-dialogs.tsx:20): the machine is online and runs the host that serves it.
		"canTerminal": m.Online && m.State == "online" && m.Capabilities.TerminalHost.Configured &&
			m.Capabilities.TerminalHost.Observed && !m.PolicyOff("terminal"),
		"canReceiveFiles": m.Online && m.Capabilities.FileReceive.Configured && m.Capabilities.FileReceive.Observed &&
			!m.PolicyOff("files"),
		"terminalBlocked": blocked(m, m.Capabilities.TerminalHost, "terminal"),
		"filesBlocked":    blocked(m, m.Capabilities.FileReceive, "files"),
	}
	if addr, ok := deviceAddress(m.AssignedIP); ok {
		row["address"], row["localAddress"] = addr.String(), m.AssignedIP
	}
	if domain != "" {
		row["dnsName"] = strings.ToLower(m.Alias) + "." + domain
	}
	row["services"] = machineServices(m.ID, domain, routes)
	return row
}

// blocked says why an action is unavailable on a machine, so the app can name the fix: "" (available), "offline",
// "not_allowed" (the access rules turn it off: an owner or admin changes them in the console) or "not_set_up" (the
// machine's Paperboat service does not run it yet: install or update Paperboat on that machine).
func blocked(m api.UserMachine, capability api.MachineCapability, action string) string {
	switch {
	case !m.Online || m.State != "online":
		return "offline"
	case m.PolicyOff(action):
		return "not_allowed"
	case !capability.Configured || !capability.Observed:
		return "not_set_up"
	}
	return ""
}

// machineServices lists a machine's published ports, each with its <port>.<machine> host and its names, by port.
func machineServices(machineID, domain string, routes map[string]splitdns.BrowserRoute) []map[string]any {
	byPort := map[int]map[string]any{}
	for host, route := range routes {
		_, label, err := splitdns.ParseBrowserHostname(host, domain)
		if route.MachineID != machineID || err != nil || label == "" {
			continue // the front desk (*.<machine>) is not a port of its own
		}
		service, ok := byPort[route.Port]
		if !ok {
			service = map[string]any{"port": route.Port, "names": []string{}}
			byPort[route.Port] = service
		}
		if splitdns.NumericBrowserLabel(label) {
			service["host"] = host
		} else {
			service["names"] = append(service["names"].([]string), label)
		}
	}
	out := make([]map[string]any, 0, len(byPort))
	for _, port := range slices.Sorted(maps.Keys(byPort)) {
		slices.Sort(byPort[port]["names"].([]string))
		out = append(out, byPort[port])
	}
	return out
}

// refreshInventory reads the account's machines and the deployment's local-access domain (server discovery, never a
// built-in domain) and updates the VPN's view of them.
func (c *Core) refreshInventory(parent context.Context) ([]api.UserMachine, string, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, "", err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return nil, "", apiFailure("Paperboat could not load your machines", err)
	}
	// The gateway's names and pages; without them machines still list and connect by address.
	services, err := client.MachineServices(ctx)
	if err != nil {
		c.report("machine_services", err)
		services = c.inventory.lastServices() // a failed listing keeps the names that worked until now
	}
	domain := c.pinnedDomain()
	if domain == "" {
		if configuration, err := client.ClientConfiguration(ctx); err == nil {
			domain = c.pinDomain(configuration.LocalAccessBaseDomain)
		}
	}
	c.inventory.set(machines, services, domain)
	return machines, domain, nil
}

// The local-access domain decides which names the device answers itself and what its local CA may sign, so it is
// validated (splitdns.NormalizeBrowserDomain: a private suffix, never a public one) and pinned at first use: a later
// discovery answer cannot move the device's DNS or CA to another domain. Sign-out clears the pin.
func (c *Core) domainFile() string { return filepath.Join(c.dataDir, "local-domain") }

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

func (c *Core) pinDomain(raw string) string {
	domain, err := splitdns.NormalizeBrowserDomain(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if err != nil || !c.domainAllowed(domain) {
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
	var refused *api.APIError
	if !errors.As(err, &refused) {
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
		return failure("signed_out", "This device was signed out of Paperboat. Sign in again.", err)
	case refused.Status == 403:
		return failure("forbidden", step+": "+refusalText(refused), err)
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

// maxMachineLinks bounds each list of a machine's previews and tunnels on the device, as one console page.
const maxMachineLinks = 50

// machineLinks lists a machine's active previews and its tunnels with their public addresses, as the console's
// machine page does (GET /v1/previews and /v1/tunnels filtered by machine_id), so the device can open them. The device
// only reads them: starting, stopping and changing them stays on computers and the console.
func (c *Core) machineLinks(a arguments) (any, error) {
	machineID := a.str("machineId")
	if machineID == "" {
		return nil, failure("invalid_request", "Choose a machine first.", nil)
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	previewPage, err := client.ListPreviewLeasesFiltered(ctx, "", maxMachineLinks, url.Values{"machine_id": {machineID}, "state": {"active"}})
	if err != nil {
		return nil, apiFailure("Paperboat could not list this machine's previews", err)
	}
	tunnelPage, err := client.ListTunnelsV1Filtered(ctx, "", maxMachineLinks, url.Values{"machine_id": {machineID}})
	if err != nil {
		return nil, apiFailure("Paperboat could not list this machine's tunnels", err)
	}
	previews := make([]map[string]any, 0, len(previewPage.Items))
	for _, p := range previewPage.Items {
		if link := publicURL(p.Endpoint); link != "" {
			previews = append(previews, map[string]any{"id": p.ID, "url": link, "target": p.Target.Address, "state": p.State})
		}
	}
	tunnels := make([]map[string]any, 0, len(tunnelPage.Items))
	for _, t := range tunnelPage.Items {
		if link := publicURL(t.StableEndpoint); link != "" {
			tunnels = append(tunnels, map[string]any{"id": t.ID, "name": t.Name, "url": link, "state": t.DesiredState})
		}
	}
	return map[string]any{"previews": previews, "tunnels": tunnels}, nil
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
