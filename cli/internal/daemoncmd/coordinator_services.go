package daemoncmd

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Published LAN hosts (host services, and the hosts of a published subnet the server gave an address) are ordinary guard
// leases (AcquireMachine) under the claim key machineguard.ServiceClaimPrefix+<id>: a 127.100.128.x address, its name
// below the machine's and one listener per known port; a connection there is forwarded to the publishing machine, which
// dials the LAN target (DialService). Every OS works alike: no catch-all.

// servedLANHosts are a machine's published LAN hosts: its host services first, so they win when there are more hosts
// than this computer serves.
func servedLANHosts(services []api.LANService, names map[string][]string) []daemonrpc.ServiceUpdate {
	var named, found []daemonrpc.ServiceUpdate
	for _, service := range services {
		if service.ID == "" {
			continue
		}
		if service.Kind == wire.KindHostPort {
			found = append(found, daemonrpc.ServiceUpdate{ID: service.ID, Name: service.Name, Names: names[service.ID], Port: service.Port})
		}
		if service.Kind == wire.KindHost {
			named = append(named, daemonrpc.ServiceUpdate{ID: service.ID, Name: service.Name, Address: service.Address, Ports: string(service.Ports), Names: names[service.ID]})
		}
		for _, host := range service.Hosts {
			if ip, err := netip.ParseAddr(host.IP); err == nil && service.Kind == wire.KindSubnet {
				found = append(found, daemonrpc.ServiceUpdate{ID: lanroute.HostID(service.ID, host.Address), Name: lanaddr.HostLabels(ip), Address: host.Address, Ports: string(host.Ports), SubnetHost: true})
			}
		}
	}
	return append(named, found...)
}

// serviceHostnames are the name a published LAN host's listeners go by, always the one under its machine, and the names that
// lead to it: machines that share a name answer for neither. Without a name the host keeps its address.
func (c *Coordinator) serviceHostnames(peer *daemonrpc.PeerUpdate, service daemonrpc.ServiceUpdate, owner map[string]string) (listener string, named []string) {
	alias := strings.ToLower(peer.GetAlias())
	listener = strings.ToLower(service.Name) + "." + alias + "." + c.localDomain()
	if service.SubnetHost && owner[alias] == peer.GetPeerId() {
		return listener, []string{listener}
	}
	for _, name := range service.Names {
		named = append(named, name+"."+c.localDomain())
	}
	return listener, named
}

// maxServicePorts bounds the listeners of one service. Each is a socket the root guard holds and a few firewall rules,
// out of MaxServiceListeners for the whole computer (4096, also what systemd keeps across an update).
const maxServicePorts = wire.MaxListedPorts

// serviceRouteKey names one service listener; a changed name or port is a new listener.
func serviceRouteKey(machineID, serviceID, hostname string, port int, udp bool) string {
	return "service\x00" + machineID + "\x00" + serviceID + "\x00" + machineguard.ListenerKey(hostname, port, udp)
}

// acquireServicesLocked opens the listeners of every service of the routable peers into wanted and names, at most
// machineguard.MaxRoutedServices services and MaxServiceListeners listeners. A port another program holds, or a
// refusal, skips that listener only. c.mu held.
func (c *Coordinator) acquireServicesLocked(ctx context.Context, nameClient guardedNameClient, peers []*daemonrpc.PeerUpdate, machineNames daemonrpc.MachineNames, wanted map[string]*guardedRoute, names map[string]netip.Addr) (conflicted int, err error) {
	if c.cfg.DialService == nil {
		return 0, nil
	}
	services, listeners, skipped := 0, 0, 0
	moved := map[string]string{}
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		for _, service := range peer.GetServices() {
			set, udpSet, parseErr := parseServicePorts(service.Ports)
			hostname, named := c.serviceHostnames(peer, service, machineNames.Owner)
			label := strings.ToLower(service.Name)
			if parseErr != nil || service.ID == "" || !service.SubnetHost && (!splitdns.ValidBrowserLabel(label) || splitdns.NumericBrowserLabel(label)) {
				diagnosticlog.TryWarn("a published service the server listed is invalid; it is left out", "error", parseErr)
				continue
			}
			if len(set)+len(udpSet) == 0 {
				continue // a service with no ports yet, and an app on another device, listen nowhere
			}
			named = slices.DeleteFunc(named, func(name string) bool { return names[name].IsValid() }) // another's already
			if services >= machineguard.MaxRoutedServices {
				skipped++
				continue
			}
			services++
			serve := func(route *guardedRoute, key string) {
				wanted[key] = route
				for _, name := range named {
					names[name] = route.address
				}
				if route.address.String() != service.Address {
					moved[service.ID] = route.address.String()
				}
			}
			// A subnet's host is named by its LAN address, which may change: its listeners are its own, not the name's.
			listens := hostname
			if service.SubnetHost {
				listens = ""
			}
			preferred, addrErr := netip.ParseAddr(service.Address)
			if addrErr != nil || !machineloopback.ServiceHost(preferred) {
				preferred = netip.AddrFrom4([4]byte{127, 100, 128, 0}) // none: the guard picks a free address
			}
			tcpPorts := set.listened(maxServicePorts)
			for i, port := range slices.Concat(tcpPorts, udpSet.ports(maxServicePorts-len(tcpPorts))) {
				udp := i >= len(tcpPorts)
				if listeners >= machineguard.MaxServiceListeners {
					skipped++
					break
				}
				listeners++
				key := serviceRouteKey(peer.GetPeerId(), service.ID, listens, port, udp)
				if route, ok := c.routes[key]; ok {
					serve(route, key)
					continue
				}
				route := &guardedRoute{machineID: peer.GetPeerId(), port: port, serviceID: service.ID}
				err := c.acquireRoute(ctx, nameClient, route, machineguard.ServiceClaimPrefix+service.ID, hostname, preferred, udp)
				if errors.Is(err, machineguard.ErrPortInUse) || errors.Is(err, machineguard.ErrListenerRefused) {
					conflicted++
					continue
				}
				if err != nil {
					return conflicted, err
				}
				preferred = route.address // every listener of the service shares its claimed address
				serve(route, key)
				c.startRoute(key, route)
			}
		}
	}
	if skipped > 0 {
		diagnosticlog.TryWarn("this account publishes more LAN hosts or ports than this computer serves; the rest are not served",
			"services", machineguard.MaxRoutedServices, "listeners", machineguard.MaxServiceListeners, "not_served", skipped)
	}
	if c.cfg.ServicesMoved != nil {
		c.cfg.ServicesMoved(moved)
	}
	return conflicted, nil
}

// addServiceBrowserRoutesLocked routes each service's names through the browser gateway: <service>.<machine> and a short name
// <service>, at its default web port and <port>.<name> at any port (splitdns.ResolveBrowserRoute), dialed with
// DialService. c.mu held.
func (c *Coordinator) addServiceBrowserRoutesLocked(peers []*daemonrpc.PeerUpdate, machineNames daemonrpc.MachineNames, routes map[string]splitdns.BrowserRoute, aliases *browserAliasSet) {
	if c.cfg.DialService == nil {
		return
	}
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() {
			continue
		}
		for _, service := range peer.GetServices() {
			_, _, parseErr := parseServicePorts(service.Ports)
			_, named := c.serviceHostnames(peer, service, machineNames.Owner)
			if parseErr != nil || service.ID == "" || service.SubnetHost { // a subnet's host is opened by its address
				continue
			}
			port := cmp.Or(service.Port, wire.DefaultWebPort(service.Ports))
			for _, name := range named {
				if _, exists := routes[name]; exists || !aliases.add(name, splitdns.BrowserGatewayHostname) {
					continue
				}
				routes[name] = splitdns.BrowserRoute{Address: splitdns.ServiceDialKey(service.ID), Port: port, MachineID: peer.GetPeerId(), ServiceID: service.ID, HTTPS: wire.WebPortTLS(port), OnePort: service.Port != 0}
			}
		}
	}
}
