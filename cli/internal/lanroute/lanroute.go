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
	// ErrUnavailable: this daemon has no way to open LAN streams (no dialer configured).
	ErrUnavailable = errors.New("LAN access through Paperboat is not available on this computer")
	// ErrNoAccess: the server refused the grant: no access rule allows this user this port (Dialer returns it).
	ErrNoAccess = errors.New("no access rule allows this port")
	// ErrNotAnswering: the publishing machine could not reach the address: refused, timed out or unreachable
	// (Dialer returns it, with the remote machine's reason).
	ErrNotAnswering = errors.New("nothing is answering on this port")
)

// Refusal is a refused or failed LAN stream with the sentence to show the user. Err is ErrNoAccess or
// ErrNotAnswering.
type Refusal struct {
	Err     error
	Message string
}

func (r *Refusal) Error() string { return r.Message }
func (r *Refusal) Unwrap() error { return r.Err }

// Service is one LAN service the viewer snapshot says this user may reach (`lan_services`, CONTRACT §2). Any TCP
// port is routed (CONTRACT v1.3): the grant and the publishing machine decide each one.
type Service struct {
	ID        string
	MachineID string
	Host      string // <name>.<machine>.<domain>
	Kind      string // "host" or "subnet"
	Target    string // host: IP literal or DNS name; subnet: canonical CIDR
}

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
// this computer's own networks, the ranges left out for that overlap (to say so), and the exit rule's PAC
// statements ("" when no exit node is selected).
type Routes struct {
	Hosts   []string `json:"hosts"`
	Subnets []string `json:"subnets"`
	Skipped []string `json:"skipped,omitempty"`
	Exit    string   `json:"exit,omitempty"`
}

// Dialer opens one authorized stream to a Target (a fresh grant per stream). It returns ErrNoAccess when the grant
// is refused and ErrNotAnswering when the publishing machine cannot reach the address.
type Dialer func(context.Context, Target) (net.Conn, error)

type route struct {
	service Service
	prefix  netip.Prefix // subnet services only
}

// Router is the daemon's one route table.
type Router struct {
	dial  Dialer
	local func() ([]netip.Prefix, bool) // false: this computer's networks could not be read

	mu     sync.RWMutex
	byHost map[string]route
	nets   []route
	exit   ExitRule
}

// NewRouter returns an empty table. A nil dial makes OpenLAN answer ErrUnavailable.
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
			if ok && service.Target != "" {
				byHost[host] = route{service: service}
			}
		case "subnet":
			prefix, err := netip.ParsePrefix(service.Target)
			if err == nil && prefix == prefix.Masked() && !prefix.Addr().Is4In6() && !overlapsAny(prefix, neverRouted) {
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
	local, known := r.local()
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := Routes{Hosts: make([]string, 0, len(r.byHost)), Subnets: []string{}}
	for host := range r.byHost {
		result.Hosts = append(result.Hosts, host)
	}
	sort.Strings(result.Hosts)
	for _, n := range r.nets {
		if !known || overlapsAny(n.prefix, local) {
			result.Skipped = append(result.Skipped, n.prefix.String())
		} else {
			result.Subnets = append(result.Subnets, n.prefix.String())
		}
	}
	if r.exit != nil {
		result.Exit = r.exit.PAC()
	}
	return result, nil
}

// Resolve picks the route for host:port: a published service name, then the most specific published subnet
// holding an IP literal, then the exit node. Every port is routed; the grant decides it.
func (r *Router) Resolve(host string, port uint16) (Target, error) {
	if port == 0 {
		return Target{}, ErrNotRouted
	}
	local, known := r.local()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		addr = addr.Unmap()
		if addr.Zone() != "" || !addr.IsGlobalUnicast() || overlapsAny(netip.PrefixFrom(addr, addr.BitLen()), neverRouted) {
			return Target{}, ErrNotRouted // loopback, link-local, multicast, unspecified: never through another machine
		}
		host = addr.String()
		for _, n := range r.nets {
			if known && n.prefix.Contains(addr) && !overlapsAny(n.prefix, local) {
				return Target{Kind: KindLANService, MachineID: n.service.MachineID, ServiceID: n.service.ID, Address: net.JoinHostPort(host, strconv.Itoa(int(port)))}, nil
			}
		}
	} else if name, ok := normalizeName(host); ok {
		host = name
		if found, ok := r.byHost[name]; ok {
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

// OpenLAN resolves host:port and opens one authorized stream to it. A refused grant or an address nobody answers
// on comes back as a Refusal naming the port and host.
func (r *Router) OpenLAN(ctx context.Context, host string, port uint16) (net.Conn, error) {
	target, err := r.Resolve(host, port)
	if err != nil {
		return nil, err
	}
	if r.dial == nil {
		return nil, ErrUnavailable
	}
	conn, err := r.dial(ctx, target)
	if err == nil {
		return conn, nil
	}
	where := "port " + strconv.Itoa(int(port)) + " of " + strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	switch {
	case errors.Is(err, ErrNoAccess):
		return nil, &Refusal{Err: ErrNoAccess, Message: "No access to " + where + ": an access rule must allow it."}
	case errors.Is(err, ErrNotAnswering):
		return nil, &Refusal{Err: ErrNotAnswering, Message: "Nothing is answering on " + where + "."}
	}
	return nil, err
}

// neverRouted are ranges no LAN route covers, whatever was published: loopback, link-local, unspecified and
// multicast (they would mean the publishing machine itself, or nothing).
var neverRouted = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("::/127"), netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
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

func overlapsAny(prefix netip.Prefix, local []netip.Prefix) bool {
	for _, own := range local {
		if prefix.Overlaps(own) {
			return true
		}
	}
	return false
}

// LocalPrefixes is the networks of this computer's interfaces (loopback and link-local are never routed anyway).
// A published range overlapping one of them is not routed: those addresses are on this computer's own network.
// False when the interfaces cannot be read: then no range is routed (fail closed).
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
