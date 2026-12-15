// Package lanroute is this computer's table of the LAN routes it may use through other machines: published LAN
// services reached by name, published subnet ranges reached by raw address, and the selected exit node. The local
// daemon owns the table, because grants are issued under the user's sign-in that only it holds. The one PAC + proxy
// (hostd's worker) and `pb __ssh-proxy` ask it, over the local API, which hosts go through Paperboat and to open a
// stream to one; neither keeps a copy of the rules.
package lanroute

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Grant resource kinds a Target opens (CONTRACT §4).
const (
	KindLANService = "machine_lan_service"
	KindExit       = "machine_exit"
)

var (
	// ErrNotRouted: the host is neither a published service nor inside a published subnet this computer may use
	// (or the subnet overlaps one of this computer's own networks), and no exit node takes it.
	ErrNotRouted = errors.New("this address is not a published service or subnet you can reach from this computer")
	// ErrPortNotPublished: the host service is routed, but this port is not in its list (PortError says which).
	ErrPortNotPublished = errors.New("this port is not published for the service; add it with `pb service ports add <service> <port>`")
	// ErrUnavailable: this daemon has no way to open LAN streams (no dialer configured).
	ErrUnavailable = errors.New("LAN access through Paperboat is not available on this computer")
)

// Service is one LAN service the viewer snapshot says this user may reach (`lan_services`, CONTRACT §2).
type Service struct {
	ID        string
	MachineID string
	Host      string // <name>.<machine>.<domain>
	Kind      string // "host" or "subnet"
	Target    string // host: IP literal or DNS name; subnet: canonical CIDR
	Ports     string // host: "22,80,8000-8100", "" while none are known yet; subnet: not used (any port)
}

// PortError is a host service reached on a port outside its list.
type PortError struct {
	Service string // <name>.<machine>
	Port    uint16
}

func (e *PortError) Error() string {
	return "port " + strconv.Itoa(int(e.Port)) + " is not published for " + e.Service + "; add it with `pb service ports add " + e.Service + " " + strconv.Itoa(int(e.Port)) + "`"
}
func (e *PortError) Is(target error) bool { return target == ErrPortNotPublished }

// Target is what one stream asks the publishing machine to dial: the grant kind, the machine, the service (LAN
// services only) and the host:port it dials after its own checks (CONTRACT §4).
type Target struct {
	Kind      string
	MachineID string
	ServiceID string
	Address   string
}

// ExitRule is the selected exit node's routing rule (owned by the exit-node code, plugged in with SetExit).
// Routes decides for the proxy and the stream; PAC is the same rule as PAC statements, which may `return proxy;`
// (the variable holds the proxy directive). Hosts reach Routes lowercased, without a trailing dot, IPs canonical.
type ExitRule interface {
	MachineID() string
	Routes(host string) bool
	PAC() string
}

// Routes is the table as the PAC and ssh need it now: service names, subnet ranges without those overlapping
// this computer's own networks, and the exit rule's PAC statements ("" when no exit node is selected).
type Routes struct {
	Hosts   []string `json:"hosts"`
	Subnets []string `json:"subnets"`
	Exit    string   `json:"exit,omitempty"`
}

// Dialer opens one authorized stream to a Target (a fresh grant per stream).
type Dialer func(context.Context, Target) (net.Conn, error)

type route struct {
	service Service
	prefix  netip.Prefix // subnet services only
}

// Router is the daemon's one route table.
type Router struct {
	dial  Dialer
	local func() []netip.Prefix

	mu     sync.RWMutex
	byHost map[string]route
	nets   []route
	exit   ExitRule
}

// NewRouter returns an empty table. A nil dial makes Open answer ErrUnavailable.
func NewRouter(dial Dialer) *Router {
	return &Router{dial: dial, local: LocalPrefixes, byHost: map[string]route{}}
}

// SetServices replaces the LAN services from the latest viewer snapshot. Entries that do not parse are left
// out: a service the client cannot check is never routed.
func (r *Router) SetServices(services []Service) {
	byHost := make(map[string]route, len(services))
	var nets []route
	for _, service := range services {
		if service.ID == "" || service.MachineID == "" {
			continue
		}
		switch service.Kind {
		case "host":
			host, ok := normalizeName(service.Host)
			if ok && service.Target != "" && validPorts(service.Ports) {
				byHost[host] = route{service: service}
			}
		case "subnet":
			prefix, err := netip.ParsePrefix(service.Target)
			if err == nil && prefix == prefix.Masked() {
				nets = append(nets, route{service: service, prefix: prefix})
			}
		}
	}
	// Longest prefix first, so the most specific published range wins.
	sort.SliceStable(nets, func(i, j int) bool { return nets[i].prefix.Bits() > nets[j].prefix.Bits() })
	r.mu.Lock()
	r.byHost, r.nets = byHost, nets
	r.mu.Unlock()
}

// SetExit selects the exit rule; nil turns the exit node off.
func (r *Router) SetExit(rule ExitRule) {
	r.mu.Lock()
	r.exit = rule
	r.mu.Unlock()
}

// LANRoutes reports the table for the PAC and ssh. Overlap with this computer's networks is checked on every
// call, so a network change takes effect at the next PAC poll.
func (r *Router) LANRoutes(context.Context) (Routes, error) {
	local := r.local()
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := Routes{Hosts: make([]string, 0, len(r.byHost)), Subnets: []string{}}
	for host := range r.byHost {
		result.Hosts = append(result.Hosts, host)
	}
	sort.Strings(result.Hosts)
	for _, n := range r.nets {
		if !overlapsAny(n.prefix, local) {
			result.Subnets = append(result.Subnets, n.prefix.String())
		}
	}
	if r.exit != nil {
		result.Exit = r.exit.PAC()
	}
	return result, nil
}

// Resolve picks the route for host:port: a published service name, then the most specific published subnet
// holding an IP literal, then the exit node.
func (r *Router) Resolve(host string, port uint16) (Target, error) {
	if port == 0 {
		return Target{}, ErrNotRouted
	}
	local := r.local()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		addr = addr.Unmap()
		host = addr.String()
		for _, n := range r.nets {
			// Subnets take any port: the publishing machine's own checks govern the address.
			if !n.prefix.Contains(addr) || overlapsAny(n.prefix, local) {
				continue
			}
			return Target{Kind: KindLANService, MachineID: n.service.MachineID, ServiceID: n.service.ID, Address: net.JoinHostPort(host, strconv.Itoa(int(port)))}, nil
		}
	} else if name, ok := normalizeName(host); ok {
		host = name
		if found, ok := r.byHost[name]; ok {
			if !portAllowed(found.service.Ports, port) {
				return Target{}, &PortError{Service: serviceLabel(name), Port: port}
			}
			return Target{Kind: KindLANService, MachineID: found.service.MachineID, ServiceID: found.service.ID, Address: net.JoinHostPort(found.service.Target, strconv.Itoa(int(port)))}, nil
		}
	} else {
		return Target{}, ErrNotRouted
	}
	if r.exit != nil && r.exit.Routes(host) {
		return Target{Kind: KindExit, MachineID: r.exit.MachineID(), Address: net.JoinHostPort(host, strconv.Itoa(int(port)))}, nil
	}
	return Target{}, ErrNotRouted
}

// OpenLAN resolves host:port and opens one authorized stream to it.
func (r *Router) OpenLAN(ctx context.Context, host string, port uint16) (net.Conn, error) {
	target, err := r.Resolve(host, port)
	if err != nil {
		return nil, err
	}
	if r.dial == nil {
		return nil, ErrUnavailable
	}
	return r.dial(ctx, target)
}

// normalizeName lowercases a DNS name and drops one trailing dot; anything that is not a plain DNS name fails.
func normalizeName(host string) (string, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || len(host) > 253 {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return "", false
			}
		}
	}
	return host, true
}

// serviceLabel is the `<name>.<machine>` form of a service host name, as pb service commands take it.
func serviceLabel(host string) string {
	if labels := strings.SplitN(host, ".", 3); len(labels) == 3 {
		return labels[0] + "." + labels[1]
	}
	return host
}

// validPorts accepts the canonical port set: "" (none known yet) or up to 32 comma-separated ports or
// low-high ranges. There is no "all".
func validPorts(spec string) bool {
	if spec == "" {
		return true
	}
	parts := strings.Split(spec, ",")
	if len(parts) > 32 {
		return false
	}
	for _, part := range parts {
		if _, _, ok := portRange(part); !ok {
			return false
		}
	}
	return true
}

func portAllowed(spec string, port uint16) bool {
	if spec == "" {
		return false
	}
	for _, part := range strings.Split(spec, ",") {
		if low, high, ok := portRange(part); ok && port >= low && port <= high {
			return true
		}
	}
	return false
}

func portRange(part string) (uint16, uint16, bool) {
	lowText, highText, isRange := strings.Cut(part, "-")
	if !isRange {
		highText = lowText
	}
	low, lowErr := strconv.ParseUint(lowText, 10, 16)
	high, highErr := strconv.ParseUint(highText, 10, 16)
	if lowErr != nil || highErr != nil || low == 0 || high < low {
		return 0, 0, false
	}
	return uint16(low), uint16(high), true
}

func overlapsAny(prefix netip.Prefix, local []netip.Prefix) bool {
	for _, own := range local {
		if prefix.Overlaps(own) {
			return true
		}
	}
	return false
}

// LocalPrefixes is the networks of this computer's interfaces that are up (loopback excluded). A published range
// overlapping one of them is never routed: those addresses are on this computer's own network.
func LocalPrefixes() []netip.Prefix {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var result []netip.Prefix
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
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
	return result
}
