package daemoncmd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// Published LAN host services (CONTRACT §5, v1.2): each gets a guard-claimed 127.100.128.x, its name
// <service>.<machine>.<domain> and one listener per known port; a connection there is forwarded to the publishing
// machine, which dials the LAN target (DialService). Every OS works alike: no catch-all.

// serviceNameClient is the guard client's service side (machineguard.Client); a guard without FeatureServices, or
// a test client without these methods, serves no services.
type serviceNameClient interface {
	AcquireService(ctx context.Context, account, service, hostname string, preferred netip.Addr, port int) (net.Listener, netip.Addr, error)
	ReplaceServiceClaims(ctx context.Context, account string, services []string) error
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
func (c *Coordinator) acquireServicesLocked(ctx context.Context, nameClient guardedNameClient, peers []*daemonrpc.PeerUpdate, wanted map[string]*guardedRoute, names map[string]netip.Addr) (conflicted int, err error) {
	client, ok := nameClient.(serviceNameClient)
	if !ok || !c.guardServices || c.cfg.DialService == nil {
		return 0, nil
	}
	services, listeners, skipped := 0, 0, 0
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		for _, service := range peer.GetServices() {
			set, parseErr := parsePorts(service.Ports)
			hostname := strings.ToLower(service.Name) + "." + strings.ToLower(peer.GetAlias()) + "." + c.localDomain()
			if parseErr != nil || service.ID == "" || service.Name == "" {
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
					wanted[key], names[hostname] = route, route.address
					continue
				}
				listener, assigned, err := client.AcquireService(ctx, c.cfg.AccountID, service.ID, hostname, preferred, port)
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
				wanted[key], names[hostname] = route, assigned
				c.routes[key] = route
				c.wg.Add(1)
				go c.serveRoute(route)
			}
		}
	}
	if skipped > 0 {
		diagnosticlog.TryWarn("this account publishes more services or ports than this computer serves; the rest are not served",
			"services", machineguard.MaxRoutedServices, "listeners", machineguard.MaxServiceListeners, "not_served", skipped)
	}
	return conflicted, nil
}

// replaceServiceClaimsLocked releases the claims of services no longer listed, against the last complete service
// list (every machine's, online or not). c.mu held.
func (c *Coordinator) replaceServiceClaimsLocked(ctx context.Context, nameClient guardedNameClient) {
	client, ok := nameClient.(serviceNameClient)
	if !ok || !c.guardServices || c.cfg.AccountID == "" || c.claimServices == nil {
		return
	}
	if err := client.ReplaceServiceClaims(ctx, c.cfg.AccountID, c.claimServices); err != nil {
		diagnosticlog.TryWarn("local service address claims were not updated; the guard keeps them", "error", err)
	}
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
// DialService. The route's address is the service's server address, the unique key the gateway dials by. c.mu held.
func (c *Coordinator) addServiceBrowserRoutesLocked(peers []*daemonrpc.PeerUpdate, routes map[string]splitdns.BrowserRoute, aliases *browserAliasSet) {
	if !c.guardServices || c.cfg.DialService == nil {
		return
	}
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		for _, service := range peer.GetServices() {
			address, addrErr := netip.ParseAddr(service.Address)
			set, parseErr := parsePorts(service.Ports)
			name := strings.ToLower(service.Name) + "." + strings.ToLower(peer.GetAlias()) + "." + c.localDomain()
			if addrErr != nil || parseErr != nil || !machineloopback.ServiceHost(address) || service.ID == "" {
				continue
			}
			if _, exists := routes[name]; exists || !aliases.add(name, splitdns.BrowserGatewayHostname) {
				continue
			}
			port := defaultWebPort(set)
			routes[name] = splitdns.BrowserRoute{Address: address, Port: port, MachineID: peer.GetPeerId(), ServiceID: service.ID, HTTPS: port == 443}
		}
	}
}
