package daemoncmd

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// Published LAN hosts (host services, and the hosts of a published subnet the server gave an address) are ordinary guard
// leases (AcquireMachine) under the claim key machineguard.ServiceClaimPrefix+<id>: a 127.100.128.x address, its name
// below the machine's and one listener per known port; a connection there is forwarded to the publishing machine, which
// dials the LAN target (DialService). Every OS works alike: no catch-all.

// servedLANHosts are a machine's published LAN hosts: its host services first, so they win when there are more hosts
// than this computer serves.
func servedLANHosts(services []api.LANService) []daemonrpc.ServiceUpdate {
	var named, found []daemonrpc.ServiceUpdate
	for _, service := range services {
		if service.ID == "" {
			continue
		}
		if service.Kind == "host" {
			named = append(named, daemonrpc.ServiceUpdate{ID: service.ID, Name: service.Name, Address: service.Address, Ports: service.Ports})
		}
		for _, host := range service.Hosts {
			if ip, err := netip.ParseAddr(host.IP); err == nil && service.Kind == "subnet" {
				found = append(found, daemonrpc.ServiceUpdate{ID: lanroute.HostID(service.ID, ip), Name: lanaddr.HostLabels(ip), Address: host.Address, Ports: host.Ports, SubnetHost: true})
			}
		}
	}
	return append(named, found...)
}

// maxServicePorts bounds the listeners of one service; a wider set listens on its lowest ports.
const maxServicePorts = 64

// serviceRouteKey names one service listener; a changed name or port is a new listener.
func serviceRouteKey(machineID, serviceID, hostname string, port int) string {
	return "service\x00" + machineID + "\x00" + serviceID + "\x00" + hostname + "\x00" + strconv.Itoa(port)
}

// acquireServicesLocked opens the listeners of every service of the routable peers into wanted and names, at most
// machineguard.MaxRoutedServices services and MaxServiceListeners listeners. A port another program holds, or a
// refusal, skips that listener only. c.mu held.
func (c *Coordinator) acquireServicesLocked(ctx context.Context, nameClient guardedNameClient, peers []*daemonrpc.PeerUpdate, machineNames daemonrpc.MachineNames, wanted map[string]*guardedRoute, names map[string]netip.Addr) (conflicted int, err error) {
	if c.cfg.DialService == nil {
		return 0, nil
	}
	services, listeners, skipped := 0, 0, 0
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		// Machines that share a name answer for neither: their services keep their addresses, without a name.
		named := machineNames.Owner[strings.ToLower(peer.GetAlias())] == peer.GetPeerId()
		for _, service := range peer.GetServices() {
			set, parseErr := parsePorts(service.Ports)
			hostname := strings.ToLower(service.Name) + "." + strings.ToLower(peer.GetAlias()) + "." + c.localDomain()
			label := strings.ToLower(service.Name)
			if parseErr != nil || service.ID == "" || !service.SubnetHost && (!splitdns.ValidBrowserLabel(label) || splitdns.NumericBrowserLabel(label)) {
				diagnosticlog.TryWarn("a published service the server listed is invalid; it is left out", "error", parseErr)
				continue
			}
			if _, exists := names[hostname]; exists || len(set) == 0 {
				continue // a name clash leaves the service out alone; a service with no ports yet listens nowhere
			}
			if services >= machineguard.MaxRoutedServices {
				skipped++
				continue
			}
			services++
			serve := func(route *guardedRoute, key string) {
				if wanted[key] = route; named {
					names[hostname] = route.address
				}
			}
			preferred, addrErr := netip.ParseAddr(service.Address)
			if addrErr != nil || !machineloopback.ServiceHost(preferred) {
				preferred = netip.AddrFrom4([4]byte{127, 100, 128, 0}) // none: the guard picks a free address
			}
			for _, port := range set.ports(maxServicePorts) {
				if listeners >= machineguard.MaxServiceListeners {
					skipped++
					break
				}
				listeners++
				key := serviceRouteKey(peer.GetPeerId(), service.ID, hostname, port)
				if route, ok := c.routes[key]; ok {
					serve(route, key)
					continue
				}
				listener, assigned, err := nameClient.AcquireMachine(ctx, c.cfg.AccountID, machineguard.ServiceClaimPrefix+service.ID, hostname, preferred, port)
				if errors.Is(err, machineguard.ErrPortInUse) || errors.Is(err, machineguard.ErrListenerRefused) {
					conflicted++
					continue
				}
				if err != nil {
					return conflicted, err
				}
				preferred = assigned // every listener of the service shares its claimed address
				routeCtx, routeCancel := context.WithCancel(c.ctx)
				route := &guardedRoute{listener: listener, address: assigned, machineID: peer.GetPeerId(), port: port,
					serviceID: service.ID, ctx: routeCtx, cancel: routeCancel}
				serve(route, key)
				c.routes[key] = route
				c.wg.Add(1)
				go c.serveRoute(route)
			}
		}
	}
	if skipped > 0 {
		diagnosticlog.TryWarn("this account publishes more LAN hosts or ports than this computer serves; the rest are not served",
			"services", machineguard.MaxRoutedServices, "listeners", machineguard.MaxServiceListeners, "not_served", skipped)
	}
	return conflicted, nil
}

// webPorts are the ports a service's bare name (<service>.<machine>) opens in the browser, first listed first.
var webPorts = []int{80, 443, 8080, 8000, 8443, 3000, 5000, 8123, 8888, 9000}

// defaultWebPort is the first listed web port of a service, else 80.
func defaultWebPort(set portSet) int {
	for _, port := range set.ports(maxServicePorts) {
		if slices.Contains(webPorts, port) {
			return port
		}
	}
	return 80
}

// addServiceBrowserRoutesLocked routes each service's name through the browser gateway: <service>.<machine> at its
// default web port and <port>.<service>.<machine> at any port (splitdns.ResolveBrowserRoute), dialed with
// DialService. c.mu held.
func (c *Coordinator) addServiceBrowserRoutesLocked(peers []*daemonrpc.PeerUpdate, machineNames daemonrpc.MachineNames, routes map[string]splitdns.BrowserRoute, aliases *browserAliasSet) {
	if c.cfg.DialService == nil {
		return
	}
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || machineNames.Owner[strings.ToLower(peer.GetAlias())] != peer.GetPeerId() {
			continue
		}
		for _, service := range peer.GetServices() {
			set, parseErr := parsePorts(service.Ports)
			name := strings.ToLower(service.Name) + "." + strings.ToLower(peer.GetAlias()) + "." + c.localDomain()
			if parseErr != nil || service.ID == "" || service.SubnetHost { // a subnet's host is opened by its address
				continue
			}
			if _, exists := routes[name]; exists || !aliases.add(name, splitdns.BrowserGatewayHostname) {
				continue
			}
			port := defaultWebPort(set)
			routes[name] = splitdns.BrowserRoute{Address: splitdns.ServiceDialKey(service.ID), Port: port, MachineID: peer.GetPeerId(), ServiceID: service.ID, HTTPS: port == 443}
		}
	}
}
