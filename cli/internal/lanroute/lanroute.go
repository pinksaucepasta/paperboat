// Package lanroute is this computer's table of what it may use through other machines: published LAN host services,
// the hosts of published subnets, and the selected exit node. The local daemon owns it, because grants are issued under
// the user's sign-in that only it holds. The listeners on 127.100.128.x and the browser gateway open services by ID,
// `pb __ssh-proxy` opens them by name, and the one PAC + proxy (hostd's worker) takes only the exit node from it. A bare
// LAN address is never routed: the same address can exist on this computer's own network.
package lanroute

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// Grant resource kinds a Target opens.
const (
	KindLANService = "machine_lan_service"
	KindExit       = "machine_exit"
)

// Why a LAN stream was refused or failed. A Dialer returns ErrNotPublished to ErrNotAnswering; Resolve returns ErrNotRouted.
var (
	// ErrNotRouted: the name is no published service or host this user may reach, and no exit node takes it.
	ErrNotRouted = errors.New("this name is not a published service you can reach")
	// ErrExitOff is ErrNotRouted for a host that an exit node would take, while the user has none selected: a browser that
	// still has the PAC from before may go direct.
	ErrExitOff = fmt.Errorf("%w: no exit node is selected", ErrNotRouted)
	// ErrNotPublished: the service was unpublished since this computer last read the list.
	ErrNotPublished = errors.New("this service is no longer published")
	// ErrNoAccess: the server refused the grant: no access rule allows this user this port.
	ErrNoAccess = errors.New("no access rule allows this port")
	// ErrBlocked is ErrNoAccess when a deny rule covers the host, by whichever route it is reached.
	ErrBlocked = fmt.Errorf("%w: an access rule blocks it", ErrNoAccess)
	// ErrSignInDue is ErrNoAccess when only the team's company sign-in is missing.
	ErrSignInDue = fmt.Errorf("%w: the team's company sign-in is due", ErrNoAccess)
	// ErrOffline: the publishing machine could not be reached.
	ErrOffline = errors.New("the publishing machine is offline or unreachable")
	// ErrNotAnswering: the publishing machine could not reach the address: refused, timed out or unreachable.
	ErrNotAnswering = errors.New("nothing is answering on this port")
	// ErrPortClosed is ErrNotAnswering when the host itself refused the connection.
	ErrPortClosed = fmt.Errorf("%w: the connection was refused", ErrNotAnswering)
	// ErrMoved is ErrNotAnswering when the publishing machine has just found the device at another address.
	ErrMoved = fmt.Errorf("%w: the device has another address now", ErrNotAnswering)
	// ErrElsewhere is ErrNotAnswering while the publishing machine is not in the network of the service.
	ErrElsewhere = fmt.Errorf("%w: the publishing machine is not in this network now", ErrNotAnswering)
	// ErrTwoNetworks is ErrNotAnswering while the publishing machine is in two networks with the same addresses.
	ErrTwoNetworks = fmt.Errorf("%w: the publishing machine is in two networks with the same addresses", ErrNotAnswering)
	// ErrUnavailable: this daemon has no way to open LAN streams (no dialer configured).
	ErrUnavailable = errors.New("LAN access through Paperboat is not available on this computer")
)

// Refusal is a refused or failed LAN stream with the sentence to show the user: which of the reasons above it is, and
// what to do.
type Refusal struct {
	Err     error
	Message string
	cause   error
}

func (r *Refusal) Error() string   { return r.Message }
func (r *Refusal) Unwrap() []error { return []error{r.Err, r.cause} }

// DiagnosticStage keeps the failed stage of the dial for reports.
func (r *Refusal) DiagnosticStage() string {
	var staged interface{ DiagnosticStage() string }
	if errors.As(r.cause, &staged) {
		return staged.DiagnosticStage()
	}
	return "route"
}

// Title is the refusal in a few words, for a page's heading.
func (r *Refusal) Title() string {
	switch r.Err {
	case ErrSignInDue:
		return "Needs company sign-in"
	case ErrNoAccess, ErrBlocked:
		return "No access"
	case ErrOffline:
		return "The machine is offline"
	case ErrElsewhere, ErrTwoNetworks:
		return "The machine is in another network"
	case ErrNotAnswering, ErrPortClosed:
		return "Nothing is answering"
	}
	return "Not published"
}

// Service is one LAN service the viewer snapshot says this user may reach. Any TCP port is routed: the grant and the
// publishing machine decide each one.
type Service struct {
	ID        string
	MachineID string
	Machine   string   // the publishing machine's name, for messages
	Hosts     []string // host: its names with the domain, the one to show first; subnet: <machine>.<domain>; empty without a name
	Short     string   // host: the one of them that is <name>.<domain>, without the domain
	Kind      string   // "host" or "subnet"
	Target    string   // host: IP literal or DNS name; subnet: canonical CIDR
	// ByAddress has the LAN address behind each Paperboat address of it, by <address>.<machine>.<domain>.
	ByAddress map[string]string
	Port      uint16 // the only one it opens (an app on another device, for browsers alone), 0 for any
	// LANIPs are a subnet's hosts that have an address: its IP on that network, by the Paperboat address.
	LANIPs map[string]string
}

// HostID is the ID one host of a published subnet goes by on this computer (OpenService, its local address). It is
// named by its Paperboat address, which stays when the device's own address changes.
func HostID(serviceID, address string) string { return serviceID + "/" + address }

// Target is what one stream asks the publishing machine to dial: the grant kind, the machine, the service (LAN
// services only) and the host:port it dials after its own checks.
type Target struct {
	Kind      string
	MachineID string
	ServiceID string
	Address   string
	Workspace string // whose offer of the exit node is used
	// Offline: the server lists the exit node as offline. While it was in use just before, it is still tried: the list is
	// behind after an outage of the server.
	Offline bool
}

// ExitRule is the selected exit node's routing rule (owned by the exit-node code, plugged in with SetExit).
// Routes decides for the proxy and the stream; PAC is the same rule as PAC statements, which may `return proxy;`
// (the variable holds the proxy directive). Unusable is why the selected exit cannot carry traffic now (ErrOffline,
// ErrNoAccess) or nil: its hosts are still routed, and refused, so nothing leaves it silently. Hosts reach Routes lowercased, without a trailing dot, IPs canonical.
type ExitRule interface {
	Selected() (machine, workspace string)
	Routes(host string) bool
	// Off reports that the user has no exit node selected and host is one it would take; false when that is not known.
	Off(host string) bool
	PAC() string
	Unusable() error
	// Direct are hosts that stay direct and whose open connections a switch to the exit node leaves alone.
	Direct() []string
}

// Routes is what the PAC needs: the exit rule's statements ("" while no exit node is selected). Moved is for pb: the
// address of each published host (service ID, or HostID) that this computer serves at another one than the server
// gave it, because someone else on this computer, or another team, holds that one.
type Routes struct {
	Exit string `json:"exit,omitempty"`
	// ExitNode names the selected exit node ("" for none): another one can have the same statements.
	ExitNode string `json:"exit_node,omitempty"`
	// ExitDirect is ExitRule.Direct while an exit node is selected.
	ExitDirect []string          `json:"exit_direct,omitempty"`
	Moved      map[string]string `json:"moved,omitempty"`
	// Short are the hosts that are reached as <name>.<domain>, without a machine's name.
	Short []string `json:"short,omitempty"`
}

// Dialer opens one authorized stream to a Target (a fresh grant per stream). Its errors wrap ErrNotPublished,
// ErrNoAccess, ErrOffline or ErrNotAnswering when that is why.
type Dialer func(context.Context, Target) (net.Conn, error)

// PacketDialer is a Dialer for UDP: one channel for the packets of every local client.
type PacketDialer func(context.Context, Target, udpflow.Handler) (udplink.Packets, error)

type subnet struct {
	service Service
	prefix  netip.Prefix
}

// addressed is one published host, or one of a subnet, by its Paperboat address.
type addressed struct {
	service Service
	target  string
}

// Router is the daemon's one route table.
type Router struct {
	dial    Dialer
	packets PacketDialer

	mu      sync.RWMutex
	byHost  map[string]Service   // host services by name
	byAddr  map[string]addressed // published hosts by <127.100.128.x>.<machine>.<domain>
	byID    map[string]Service   // host services
	subnets map[string][]subnet  // by <machine>.<domain>, most specific range first
	ranges  map[string]subnet    // subnet services by ID
	exit    ExitRule
	offline map[string]string // <machine>.<domain> of a machine that is not online, to its name
	away    map[string]string // <name>.<domain> of a host whose machine is offline, to the machine's name
	ports   map[string]string // <name>.<domain> of a published app whose machine is offline, to the machine's name
	blocked map[string]bool   // names an access rule closes to this user
	moved   map[string]string
	short   []string      // hosts named <name>.<domain>, sorted (Service.Short)
	changed chan struct{} // closed when the services are replaced
}

// NewRouter returns an empty table. A nil dial makes OpenLAN answer ErrUnavailable.
func NewRouter(dial Dialer) *Router { return &Router{dial: dial} }

// WithPackets gives the table what opens UDP ports; it is called before the table is used.
func (r *Router) WithPackets(packets PacketDialer) *Router {
	r.packets = packets
	return r
}

// SetServices replaces the LAN services from the latest viewer snapshot. Entries that do not parse are left
// out: a service the client cannot check is never routed.
func (r *Router) SetServices(services []Service) {
	byHost, byID := make(map[string]Service, len(services)), make(map[string]Service, len(services))
	subnets, ranges, byAddr := map[string][]subnet{}, map[string]subnet{}, map[string]addressed{}
	var short []string
	for _, service := range services {
		if service.ID == "" || service.MachineID == "" {
			continue
		}
		var hosts []string // machines sharing a name have none: their services go by address
		for _, name := range service.Hosts {
			if host, ok := normalizeName(name); ok {
				hosts = append(hosts, host)
			}
		}
		switch service.Kind {
		case "host":
			if service.Target == "" {
				continue
			}
			byID[service.ID] = service
			for _, host := range hosts {
				byHost[host] = service
			}
			if service.Short != "" {
				short = append(short, service.Short)
			}
		case "subnet":
			prefix, err := netip.ParsePrefix(service.Target)
			if err != nil || prefix != prefix.Masked() || lanaddr.BlockedRange(prefix) {
				continue
			}
			ranges[service.ID] = subnet{service, prefix}
			for _, host := range hosts {
				subnets[host] = append(subnets[host], subnet{service, prefix})
			}
		}
		for name, target := range service.ByAddress {
			byAddr[name] = addressed{service, target}
		}
	}
	for _, list := range subnets {
		sort.SliceStable(list, func(i, j int) bool { return list[i].prefix.Bits() > list[j].prefix.Bits() })
	}
	sort.Strings(short)
	r.mu.Lock()
	r.byHost, r.byID, r.byAddr, r.subnets, r.ranges, r.short = byHost, byID, byAddr, subnets, ranges, short
	if r.changed != nil {
		close(r.changed)
		r.changed = nil
	}
	r.mu.Unlock()
}

// Short are the names of the hosts reached without a machine's name, sorted, those of an offline machine included.
func (r *Router) Short() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.shortNames()
}

func (r *Router) shortNames() []string {
	short := slices.Clone(r.short)
	for name := range r.away {
		label, _, _ := strings.Cut(name, ".")
		short = append(short, label)
	}
	slices.Sort(short)
	return slices.Compact(short)
}

// SetRefused says why names the snapshot gives no route for are refused, instead of as not published: offline has the
// machines that are not online, by <machine>.<domain>, away the hosts they published as <name>.<domain>, and blocked
// the service names an access rule closes.
func (r *Router) SetRefused(offline, away map[string]string, blocked map[string]bool) {
	r.mu.Lock()
	r.offline, r.away, r.blocked = offline, away, blocked
	r.mu.Unlock()
}

// SetOfflinePorts is SetRefused's away for published apps: no host answers at these names, so Short leaves them out.
func (r *Router) SetOfflinePorts(ports map[string]string) {
	r.mu.Lock()
	r.ports = ports
	r.mu.Unlock()
}

// OfflineNames are the machines that are offline, as <machine>.<domain>, and the short names of what they published.
func (r *Router) OfflineNames() (machines, short []string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	short = slices.AppendSeq(slices.Collect(maps.Keys(r.away)), maps.Keys(r.ports))
	slices.Sort(short)
	return slices.Sorted(maps.Keys(r.offline)), slices.Compact(short)
}

// Offline is why name is an offline machine's or one of the names under it; else nil.
func (r *Router) Offline(name string) *Refusal {
	r.mu.RLock()
	alias := r.offline[name]
	r.mu.RUnlock()
	if alias != "" {
		return offlineRefusal(alias)
	}
	_, err := r.Resolve(name, 0)
	if refusal := (*Refusal)(nil); errors.As(err, &refusal) && errors.Is(refusal.Err, ErrOffline) {
		return refusal
	}
	return nil
}

// SetExit selects the exit rule; nil turns the exit node off.
func (r *Router) SetExit(rule ExitRule) {
	r.mu.Lock()
	r.exit = rule
	r.mu.Unlock()
}

// ExitRoutes reports whether host goes through the selected exit node.
func (r *Router) ExitRoutes(host string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.exit != nil && r.exit.Routes(host)
}

// SetMoved replaces the addresses LANRoutes reports as moved. The map is not changed afterwards.
func (r *Router) SetMoved(moved map[string]string) {
	r.mu.Lock()
	r.moved = moved
	r.mu.Unlock()
}

// LANRoutes reports what the PAC sends through the proxy, and the moved addresses.
func (r *Router) LANRoutes(context.Context) (Routes, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	routes := Routes{Moved: r.moved, Short: r.shortNames()}
	if r.exit != nil {
		routes.Exit = r.exit.PAC()
		if machine, workspace := r.exit.Selected(); routes.Exit != "" {
			routes.ExitNode, routes.ExitDirect = exitNodeID(machine, workspace), r.exit.Direct()
		}
	}
	return routes, nil
}

// Resolve picks the route for host:port: a published service's name, a host of a published subnet
// (<address>.<machine>.<domain>, its own address or its Paperboat one), then the exit node. Every port is routed; the grant decides it. A host no route takes
// is a Refusal.
func (r *Router) Resolve(host string, port uint16) (Target, error) {
	target, _, err := r.resolve(host, port)
	return target, err
}

func (r *Router) resolve(host string, port uint16) (Target, string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if _, refused := lanaddr.Blocked(addr); refused {
			return Target{}, "", notRouted(host)
		}
		host = addr.Unmap().String()
	} else if name, ok := normalizeName(host); ok {
		host = name
		if service, ok := r.byHost[name]; ok {
			return service.target(service.Target, port), service.Machine, nil
		}
		if at, ok := r.byAddr[name]; ok {
			return at.service.target(at.target, port), at.service.Machine, nil
		}
		if addr, machine, ok := lanaddr.CutHostLabels(name); ok {
			for _, n := range r.subnets[machine] {
				if n.prefix.Contains(addr) {
					return n.service.target(addr.String(), port), n.service.Machine, nil
				}
			}
		}
		if r.blocked[name] {
			return Target{}, "", blockedRefusal(name)
		}
		for machine, alias := range r.offline {
			if strings.HasSuffix(name, "."+machine) {
				return Target{}, "", offlineRefusal(alias)
			}
		}
		if alias := cmp.Or(r.away[name], r.ports[name]); alias != "" {
			return Target{}, "", offlineRefusal(alias)
		}
	} else {
		return Target{}, "", notRouted(host)
	}
	if port != 0 && r.exit != nil && r.exit.Routes(host) {
		machine, workspace := r.exit.Selected()
		return Target{Kind: KindExit, MachineID: machine, Workspace: workspace, Address: net.JoinHostPort(host, strconv.Itoa(int(port)))}, "the exit node", nil
	}
	refusal := notRouted(host)
	if port != 0 && r.exit != nil && r.exit.Off(host) {
		refusal.Err = ErrExitOff
	}
	return Target{}, "", refusal
}

func (s Service) target(host string, port uint16) Target {
	return Target{Kind: KindLANService, MachineID: s.MachineID, ServiceID: s.ID, Address: net.JoinHostPort(host, strconv.Itoa(int(port)))}
}

func blockedRefusal(what string) *Refusal {
	return &Refusal{Err: ErrBlocked, Message: "An access rule blocks " + what + ". Ask a workspace admin."}
}

func offlineRefusal(machine string) *Refusal {
	return &Refusal{Err: ErrOffline, Message: machine + " is offline, so what it publishes cannot be reached. Bring it back online, then retry."}
}

func notRouted(host string) *Refusal {
	return &Refusal{Err: ErrNotRouted, Message: host + " is not a published service or subnet host you can reach. `pb service ls` lists what you can."}
}

func exitNodeID(machine, workspace string) string { return workspace + "/" + machine }

// exitStream is a stream through an exit node. ExitNode says which (Routes.ExitNode), so that its streams can be ended
// when another one is selected.
type exitStream struct {
	net.Conn
	node string
}

func (s exitStream) ExitNode() string { return s.node }

// CloseWrite keeps half-close working through the wrapper.
func (s exitStream) CloseWrite() error {
	if half, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return s.Conn.Close()
}

// OpenLAN resolves host:port and opens one authorized stream to it. Every refusal is a Refusal naming the port and host.
func (r *Router) OpenLAN(ctx context.Context, host string, port uint16) (net.Conn, error) {
	target, machine, err := r.target(&host, port)
	if err != nil {
		return nil, err
	}
	name := host
	conn, err := r.open(ctx, target, machine, host, port, func() (Target, error) {
		target, _, err := r.target(&name, port)
		return target, err
	})
	if err == nil && target.Kind == KindExit {
		conn = exitStream{conn, exitNodeID(target.MachineID, target.Workspace)}
	}
	return conn, err
}

// target resolves host:port, writing host as messages show it, and refuses an exit node that cannot be used now.
func (r *Router) target(host *string, port uint16) (Target, string, error) {
	*host = strings.ToLower(strings.TrimSuffix(strings.Trim(*host, "[]"), "."))
	if port == 0 {
		return Target{}, "", notRouted(*host)
	}
	target, machine, err := r.resolve(*host, port)
	if err != nil {
		return Target{}, "", err
	}
	if target.Kind == KindExit {
		r.mu.RLock()
		exit := r.exit
		r.mu.RUnlock()
		if exit != nil {
			err := exit.Unusable()
			if target.Offline = err == ErrOffline; err != nil && !target.Offline {
				return Target{}, "", exitRefusal(err, err)
			}
		}
	}
	return target, machine, nil
}

// OpenLANPackets is OpenLAN for a UDP port.
func (r *Router) OpenLANPackets(ctx context.Context, host string, port uint16, handler udpflow.Handler) (udplink.Packets, error) {
	target, machine, err := r.target(&host, port)
	if err == nil && target.Offline {
		err = exitRefusal(ErrOffline, ErrOffline)
	}
	if err != nil {
		return nil, err
	}
	return r.openPackets(ctx, target, machine, host, port, handler)
}

// ExitUsable reports whether host goes through the exit node and the exit node can carry it now.
func (r *Router) ExitUsable(host string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.exit != nil && r.exit.Routes(host) && r.exit.Unusable() == nil
}

func (r *Router) openPackets(ctx context.Context, target Target, machine, host string, port uint16, handler udpflow.Handler) (udplink.Packets, error) {
	if r.packets == nil {
		return nil, ErrUnavailable
	}
	packets, err := r.packets(ctx, target, handler)
	if err != nil {
		return nil, explain(err, target, machine, host, port)
	}
	return packets, nil
}

// OpenService opens one authorized stream to a port of a published host service, by its ID, or of a subnet's host, by
// its HostID: the local listeners on 127.100.128.x and the browser gateway.
func (r *Router) OpenService(ctx context.Context, id string, port uint16) (net.Conn, error) {
	target, machine, host, err := r.service(id, port)
	if err != nil {
		return nil, err
	}
	return r.open(ctx, target, machine, host, port, func() (Target, error) {
		target, _, _, err := r.service(id, port)
		return target, err
	})
}

// OpenServicePackets is OpenService for a UDP port.
func (r *Router) OpenServicePackets(ctx context.Context, id string, port uint16, handler udpflow.Handler) (udplink.Packets, error) {
	target, machine, host, err := r.service(id, port)
	if err != nil {
		return nil, err
	}
	return r.openPackets(ctx, target, machine, host, port, handler)
}

// service is the target of a port of the published service or subnet host id, with the names messages use.
func (r *Router) service(id string, port uint16) (target Target, machine, host string, err error) {
	r.mu.RLock()
	service, ok := r.byID[id]
	host = service.Target
	if serviceID, address, isHost := strings.Cut(id, "/"); !ok && isHost {
		found := r.ranges[serviceID]
		addr, err := netip.ParseAddr(found.service.LANIPs[address])
		if ok = err == nil && found.prefix.Contains(addr); ok {
			service, host = found.service, addr.String()
		}
	}
	r.mu.RUnlock()
	if !ok || port == 0 || service.Port != 0 && port != service.Port {
		return Target{}, "", "", &Refusal{Err: ErrNotPublished, Message: "This service is no longer published. `pb service ls` lists what you can reach."}
	}
	name := host
	if len(service.Hosts) > 0 && service.Kind == "host" {
		name, _ = normalizeName(service.Hosts[0])
	}
	return service.target(host, port), service.Machine, name, nil
}

// movedWait is how long a moved device's new address may take to reach this computer.
const movedWait = 5 * time.Second

// open dials target. A device that just moved is dialed again once this computer has its new address (again).
func (r *Router) open(ctx context.Context, target Target, machine, host string, port uint16, again func() (Target, error)) (net.Conn, error) {
	if r.dial == nil {
		return nil, ErrUnavailable
	}
	conn, err := r.dial(ctx, target)
	if errors.Is(err, ErrMoved) && target.Kind == KindLANService {
		if next, ok := r.retargeted(ctx, target, again); ok {
			target = next
			conn, err = r.dial(ctx, target)
		}
	}
	if err != nil {
		return nil, explain(err, target, machine, host, port)
	}
	return conn, nil
}

// retargeted waits for the services to give another address than old's.
func (r *Router) retargeted(ctx context.Context, old Target, again func() (Target, error)) (Target, bool) {
	ctx, cancel := context.WithTimeout(ctx, movedWait)
	defer cancel()
	for {
		r.mu.Lock()
		if r.changed == nil {
			r.changed = make(chan struct{})
		}
		changed := r.changed
		r.mu.Unlock()
		if next, err := again(); err == nil && next.Address != old.Address {
			return next, true
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return Target{}, false
		}
	}
}

// explain is a failed dial as the Refusal to show, or err itself when no known reason applies.
func explain(err error, target Target, machine, host string, port uint16) error {
	if due := SignInDue(err); due != nil {
		return due
	}
	if target.Kind == KindExit && target.Offline && errors.Is(err, ErrOffline) {
		return exitRefusal(ErrOffline, err)
	}
	where := "port " + strconv.Itoa(int(port)) + " of " + host
	for _, known := range []struct {
		err     error
		message string
	}{
		{ErrBlocked, blockedRefusal(where).Message},
		{ErrNoAccess, "You don't have access to " + where + ". A workspace admin can allow it with an access rule."},
		{ErrNotPublished, host + " is no longer published by " + machine + ". `pb service ls` lists what you can reach."},
		{ErrOffline, "Paperboat could not connect to " + machine + ", which publishes " + host + ". Check that it is online, then retry."},
		{ErrElsewhere, machine + " is not in the network of " + host + " now. It works again once " + machine + " is back there. If the router there was replaced, open the service in the console and choose \"This is its network\"."},
		{ErrTwoNetworks, machine + " is connected to two networks with the same addresses, so it cannot tell which one " + host + " is in. Disconnect one of them, then retry."},
		{ErrPortClosed, "Nothing is answering on " + where + " (through " + machine + "). Check that it is running and listening on this port, then retry."},
		{ErrNotAnswering, "Nothing is answering on " + where + " (through " + machine + "). Check that it is running and listening on this port, then retry."},
	} {
		if errors.Is(err, known.err) {
			if target.Kind == KindExit && !errors.Is(known.err, ErrNotAnswering) && known.err != ErrBlocked {
				return exitRefusal(known.err, err)
			}
			return &Refusal{Err: known.err, Message: known.message, cause: err}
		}
	}
	return err
}

// SignInDue is err as a refusal that says what to do when the server refused the grant for the team's company sign-in only, else nil.
func SignInDue(err error) error {
	var refused *api.APIError
	if !errors.As(err, &refused) || refused.Code != api.TeamSSORequiredCode {
		return nil
	}
	return &Refusal{Err: ErrSignInDue, Message: refused.Error(), cause: err}
}

// PortBlocked is err as a refusal that says who can change it when a deny rule closes this port of a machine the user may
// use otherwise, else nil.
func PortBlocked(err error, port int) *Refusal {
	var refused *api.APIError
	if !errors.As(err, &refused) {
		return nil
	}
	who := map[string]string{"port_blocked_by_owner": "the machine's owner", "port_blocked_by_team": "a team admin"}[refused.Code]
	if who == "" {
		return nil
	}
	return &Refusal{Err: ErrBlocked, Message: fmt.Sprintf("An access rule blocks port %d on this machine; %s can change that.", port, who), cause: err}
}

// exitRefusal is a request the selected exit node cannot carry.
func exitRefusal(reason, cause error) *Refusal {
	if reason == ErrOffline {
		return &Refusal{Err: ErrOffline, Message: "Your exit node is offline. Bring it back online, or run `pb exit off` to use your own network.", cause: cause}
	}
	return &Refusal{Err: ErrNoAccess, Message: "You may no longer use your exit node: it is not offered any more, or an access rule changed. Run `pb exit off` to use your own network.", cause: cause}
}

// normalizeName lowercases a host name (letters, digits, hyphens; the rules the PAC applies) and drops one trailing
// dot. A name whose last label is all digits is refused: resolvers read names like 2130706433 or 010.0.0.1 as IPs.
func normalizeName(host string) (string, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || len(host) > 253 {
		return "", false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", false
	}
	return host, true
}

// LocalPrefixes is the networks of this computer's interfaces (loopback and link-local are never routed anyway).
// The exit node never takes them. False when the interfaces cannot be read: then the exit routes nothing (fail closed).
func LocalPrefixes() ([]netip.Prefix, bool) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, false
	}
	var result []netip.Prefix
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			network, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(network.IP)
			ones, _ := network.Mask.Size()
			if !ok || ip.Unmap().IsLinkLocalUnicast() {
				continue
			}
			ip = ip.Unmap()
			if ip.Is4() && ones > 32 {
				ones -= 96
			}
			if prefix, err := ip.Prefix(ones); err == nil {
				result = append(result, prefix)
			}
		}
	}
	return result, true
}
