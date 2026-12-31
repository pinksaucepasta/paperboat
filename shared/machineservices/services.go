package machineservices

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Service kinds: one of the machine's own ports, a LAN host (+ ports) reached through the machine, a LAN range, or one port of a
// published LAN host or of a host in a published range.
const (
	KindPort     = "port"
	KindHost     = "host"
	KindSubnet   = "subnet"
	KindHostPort = "host_port"
)

// Bounds of one service and of one discovery report.
const (
	MaxPortRanges   = 128
	MaxServicePorts = 1024
	// MaxListedPorts bounds the open ports one check reports, and the listeners a computer opens for one device.
	MaxListedPorts   = 128
	maxPortsText     = 1024
	MaxNeighbors     = 1024
	MaxNeighborNames = 8
	maxNameHint      = 253
	maxVendor        = 64
	MaxMDNSServices  = 16
	MaxDiscoveryBody = 256 << 10
	// MaxSubnetHosts bounds the hosts of one published subnet that hold an address.
	MaxSubnetHosts = 1024
	maxReportError = 512
	maxNetwork     = 512
)

// ErrTargetRefused refuses a target that is well formed but never a LAN service: loopback, link-local, cloud
// metadata, unspecified, multicast or broadcast addresses, and .local, .lan, localhost or single-label names.
var ErrTargetRefused = errors.New("service target refused")

// ServiceNames are the names a service works under, without the domain, the one to show first: its short name when it has one
// (ScopeTopLevel), then its name under every name of what it stands on: a machine's alias, or the names of a published host. This is the only place that derives them.
func ServiceNames(name, scope string, under []string) []string {
	var names []string
	if scope == ScopeTopLevel {
		names = append(names, name)
	}
	for _, parent := range under {
		names = append(names, name+"."+parent)
	}
	return names
}

// ServicePublish is the body of POST /v1/services. Kind port takes Port (and any Scope); kinds host and subnet take
// Target and Ports. Kind host_port takes On, the host or subnet service it stands on, a Port, and in a subnet the Target. Scope says which name is shown: a host or host_port is machine or top-level scope, a subnet always machine scope.
// Without one a service published before keeps its own, a new host gets the short name when the publisher may set those, and
// everything else the name under its machine or host.
type ServicePublish struct {
	MachineID string   `json:"machine_id,omitempty"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Port      int      `json:"port,omitempty"`
	Target    string   `json:"target,omitempty"`
	Ports     PortList `json:"ports,omitempty"`
	Scope     string   `json:"scope,omitempty"`
	On        string   `json:"on,omitempty"`
}

// PortCheck is the body of POST /v1/services/{service_id}/check: somebody opened the device, so all its ports are
// checked next. IP names the found device of a subnet service; empty for a host service.
type PortCheck struct {
	IP string `json:"ip,omitempty"`
}

// SubnetHostAdd is the body of POST /v1/services/{service_id}/hosts: one address inside the subnet.
type SubnetHostAdd struct {
	IP string `json:"ip"`
}

// ServiceChange is the body of PATCH /v1/services/{service_id}: a new name, a host service's new target (an IP address
// or a DNS name), and ports ("22", "8000-8100" or "53/udp") to add to or remove from a host or subnet service. At
// least one is set.
type ServiceChange struct {
	Name   string `json:"name,omitempty"`
	Target string `json:"target,omitempty"`
	// SameNetwork: the network the machine is in now is this service's (its router was replaced).
	SameNetwork bool     `json:"same_network,omitempty"`
	AddPorts    []string `json:"add_ports,omitempty"`
	RemovePorts []string `json:"remove_ports,omitempty"`
}

// ServiceOn is the published host or subnet a host_port stands on: it ends with it.
type ServiceOn struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type ServiceCreator struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// Service is one published service as the management API lists it.
type Service struct {
	ID           string `json:"id"`
	MachineID    string `json:"machine_id,omitempty"`
	MachineAlias string `json:"machine_alias,omitempty"`
	Name         string `json:"name"`
	// FQDN is the address to show: <name>.<machine>.<domain>; <name>.<domain> for a top-level name; <name>.*.<domain> for all
	// machines.
	FQDN string `json:"fqdn"`
	// Names are ServiceNames, all the names it works under; none for all machines.
	Names  []string `json:"names,omitempty"`
	Kind   string   `json:"kind"`
	Scope  string   `json:"scope"`
	Port   int      `json:"port,omitempty"`
	Target string   `json:"target,omitempty"`
	// On is what a host_port stands on. AppCount is how many stand on this host or subnet.
	On       *ServiceOn `json:"on,omitempty"`
	AppCount int        `json:"app_count,omitempty"`
	// Ports of a host or subnet service; empty until known.
	Ports PortList `json:"ports,omitempty"`
	// PortsChecking: the publishing machine is checking the host's common ports; found ones join Ports.
	PortsChecking bool   `json:"ports_checking"`
	Address       string `json:"address,omitempty"`
	// HostCount is how many hosts of a subnet service have an address (GET /v1/services/{service_id}/hosts).
	HostCount int    `json:"host_count,omitempty"`
	MAC       string `json:"mac,omitempty"`
	// Wake is the last Wake-on-LAN request of the past ten minutes and what became of it.
	Wake *WakeState `json:"wake,omitempty"`
	// LastSeen is set while the publishing machine no longer sees a host service's device on its network: since when.
	LastSeen *time.Time `json:"last_seen,omitempty"`
	// PortsMore: the device has more open ports than are listed.
	PortsMore bool `json:"ports_more,omitempty"`
	// Elsewhere: the machine is not in this host's or subnet's network now, so nothing in it is reached.
	Elsewhere bool           `json:"elsewhere,omitempty"`
	CreatedBy ServiceCreator `json:"created_by"`
	CreatedAt time.Time      `json:"created_at"`
	CanManage bool           `json:"can_manage"`
	// CanMaintain: they may rename and unpublish it; CanManage also moves it to another port or address.
	CanMaintain    bool `json:"can_maintain"`
	ReachableByYou bool `json:"reachable_by_you"`
}

// LANService is a host, subnet or host_port service in the viewer snapshot (GET /v1/machine-services): only services the
// viewer may reach are sent, so a name never grants anything.
type LANService struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Names are ServiceNames.
	Names  []string `json:"names"`
	Target string   `json:"target"`
	Ports  PortList `json:"ports"`
	// Port is the one a host_port opens; it has a name for browsers and no address.
	Port int `json:"port,omitempty"`
	// Address is the server's preferred client address (127.100.128.1-127.100.255.254) of a host service.
	Address string `json:"address,omitempty"`
	// Hosts are a subnet service's hosts that have an address: found by a scan, added or used once.
	Hosts []SubnetHost `json:"hosts,omitempty"`
	// Workspace is the one it was published in, "personal" or a team: its name is that workspace's.
	Workspace string `json:"workspace"`
}

// SubnetHost is one host of a published subnet: reached at Address in every app, and over ssh by its name
// (lanaddr.HostLabels above the machine's name). The rest of the range gets no address until it is used.
type SubnetHost struct {
	IP      string   `json:"ip"`
	Address string   `json:"address"`
	Ports   PortList `json:"ports"`
	// Name is what the scans say it is called (ShownName), for display only.
	Name          string `json:"name,omitempty"`
	PortsChecking bool   `json:"ports_checking"`
	// LastSeen is set while the publishing machine no longer sees the device on its network: since when. It keeps its
	// address.
	LastSeen *time.Time `json:"last_seen,omitempty"`
	// PortsMore: the device has more open ports than are listed.
	PortsMore bool `json:"ports_more,omitempty"`
	// ServiceID is set in a subnet's host list when the device is published as a service of its own: Name and Address
	// are that service's.
	ServiceID string `json:"service_id,omitempty"`
}

// Neighbor is one LAN neighbour a machine found (the ARP/neighbour table and mDNS answers), with what names it.
type Neighbor struct {
	IP     string `json:"ip"`
	MAC    string `json:"mac,omitempty"`
	Vendor string `json:"vendor,omitempty"`
	Model  string `json:"model,omitempty"`
	Kind   string `json:"kind,omitempty"`
	// Name is what the device is called (ShownName, or its published name): set by the server.
	Name string `json:"name,omitempty"`
	// Names are hints (mDNS, the router, UPnP, NetBIOS), the best first; never a publish target and never resolved by Paperboat.
	Names        []string      `json:"names"`
	Sources      []string      `json:"sources"`
	MDNSServices []MDNSService `json:"mdns_services"`
	// PublishedServiceID is set by the server when a host service of the machine targets this address.
	PublishedServiceID string    `json:"published_service_id,omitempty"`
	LastSeen           time.Time `json:"last_seen"`
}

type MDNSService struct {
	Type string `json:"type"`
	Port int    `json:"port"`
}

// Discovery is GET /v1/machines/{machine_id}/discovered.
type Discovery struct {
	State       string     `json:"state"`
	RequestedAt *time.Time `json:"requested_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Error       string     `json:"error,omitempty"`
	Warm        bool       `json:"warm"`
	Items       []Neighbor `json:"items"`
}

// Discovery states.
const (
	DiscoveryIdle    = "idle"
	DiscoveryPending = "pending"
	DiscoveryDone    = "done"
	DiscoveryFailed  = "failed"
)

// DiscoveryReport is what a machine posts to /v1/runtime-discoveries: its neighbours for a discovery, or why the
// scan failed; or, with Probe set (and nothing else), the result of a host service's common-port check; or, with
// Learned set (and nothing else), the MAC of a host service that had none; or, with Woke set (and nothing else), what
// became of a wake request; or, with Seen set (and nothing else), what the machine's own scan of its network sees.
type DiscoveryReport struct {
	RequestedAt time.Time    `json:"requested_at"`
	Items       []Neighbor   `json:"items"`
	Error       string       `json:"error,omitempty"`
	Probe       *ProbeReport `json:"probe,omitempty"`
	Learned     *LearnedMAC  `json:"learned,omitempty"`
	Woke        *WakeReport  `json:"woke,omitempty"`
	Seen        *Sighting    `json:"seen,omitempty"`
	Used        *UsedPort    `json:"used,omitempty"`
	// Networks, set alone: in which services' networks the machine is, where that changed.
	Networks []ServiceNetwork `json:"networks,omitempty"`
}

// ServiceNetwork says whether the machine is in the network of a service, and with Network what tells that network from
// another with the same addresses.
type ServiceNetwork struct {
	ServiceID string `json:"service_id"`
	Network   string `json:"network,omitempty"`
	Here      bool   `json:"here"`
}

// UsedPort is a TCP port the machine just connected to on a published device or a found one, by the device's address or
// name, so a port nothing listed yet joins the list.
type UsedPort struct {
	Target string `json:"target"`
	Port   int    `json:"port"`
}

// Sighting is what a publishing machine sees of the devices on its network, sent without being asked, when it changed.
type Sighting struct {
	Items []Neighbor `json:"items"`
	// Follow: Items hold every address that answers for their MACs, so a published device seen only at another address
	// has moved there.
	Follow bool `json:"follow"`
	// Complete: Items are everything that answers, so a device that is not listed is gone.
	Complete bool `json:"complete"`
}

// Moved is one published device the server moved to the address its MAC answers at now.
type Moved struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SightingAnswer is the server's answer to a Sighting.
type SightingAnswer struct {
	Moved []Moved `json:"moved"`
	// Again: another device has the address of one that left, and takes its place with the next complete sighting.
	Again bool `json:"again,omitempty"`
}

// LANWatch is what a publishing machine looks after on its networks: its host and subnet services, and the devices it
// follows by MAC (published hosts with an IP target, and the hosts found in its subnets).
type LANWatch struct {
	Services []WatchedService `json:"services"`
	Devices  []WatchedDevice  `json:"devices"`
}

// WatchedService is a published host or subnet: its Target, the Network it is in ("" until the machine told it), and
// whether the server has the machine in that network now.
type WatchedService struct {
	ID      string `json:"id"`
	Target  string `json:"target"`
	Network string `json:"network"`
	Here    bool   `json:"here"`
}

// WatchedDevice is one address of LANWatch, with its MAC while the server knows it.
type WatchedDevice struct {
	ServiceID string `json:"service_id"`
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
}

// MovedTo is where the device with mac, published at from, answers now according to seen: the one private IPv4 address
// with its MAC. It refuses a randomised or group MAC, an address that is not private, a MAC that answers at more than
// one address (a router or proxy ARP, or the old address still answering) and one that answers at from.
func MovedTo(mac, from string, seen []Neighbor) (netip.Addr, bool) {
	card, err := net.ParseMAC(mac)
	old, oldErr := netip.ParseAddr(from)
	if err != nil || oldErr != nil || len(card) != 6 || card[0]&3 != 0 || !old.Is4() {
		return netip.Addr{}, false
	}
	var to netip.Addr
	for _, n := range seen {
		addr, err := netip.ParseAddr(n.IP)
		if err != nil || !addr.Is4() || !strings.EqualFold(n.MAC, card.String()) {
			continue
		}
		if to.IsValid() && to != addr {
			return netip.Addr{}, false
		}
		to = addr
	}
	if _, blocked := lanaddr.Blocked(to); blocked || !to.IsPrivate() || to == old {
		return netip.Addr{}, false
	}
	return to, true
}

// LearnedMAC is the MAC the publishing machine's neighbour table holds for a host service's target.
type LearnedMAC struct {
	ServiceID string `json:"service_id"`
	Target    string `json:"target"`
	MAC       string `json:"mac"`
}

// ProbeReport is the open ports a machine found on a host service's target (ProbeRequest), or why it could not check.
type ProbeReport struct {
	ServiceID   string    `json:"service_id"`
	RequestedAt time.Time `json:"requested_at"`
	// Target is the probed target, telling a subnet's hosts apart.
	Target    string `json:"target"`
	OpenPorts []int  `json:"open_ports"`
	// OpenUDPPorts are the ports whose protocol the host answered (DNS, NTP).
	OpenUDPPorts []int  `json:"open_udp_ports"`
	Error        string `json:"error,omitempty"`
	// MAC is the target's, when the machine's neighbour table holds it.
	MAC string `json:"mac,omitempty"`
	// Full: every TCP port was checked, so a listed one that is not here was closed. More: more were open than fit.
	Full bool `json:"full,omitempty"`
	More bool `json:"more,omitempty"`
}

// LANRequests is what a machine fetches from /v1/runtime-lan-requests when its lan_requests topic moves: a pending
// discovery to run, host services whose common ports to check (probe_host), the wake requests to send
// (fetching them hands them over) and the host services whose MAC is still unknown.
type LANRequests struct {
	Discovery *DiscoveryRequest `json:"discovery"`
	Probes    []ProbeRequest    `json:"probes"`
	Wakes     []WakeRequest     `json:"wakes"`
	MACs      []MACRequest      `json:"macs"`
	// Watch is what the machine scans for by itself; nil or empty, it does not scan.
	Watch LANWatch `json:"watch"`
	// Check is the one device whose every TCP port the machine checks next, when one is due.
	Check *ProbeRequest `json:"check,omitempty"`
}

// MACRequest asks the publishing machine to report Target's MAC once its neighbour table holds it.
type MACRequest struct {
	ServiceID string `json:"service_id"`
	Target    string `json:"target"`
}

// ProbeRequest asks the publishing machine to try a fixed short list of common TCP and UDP ports on Target (one
// host, never a range) and report the open ones with the same RequestedAt.
type ProbeRequest struct {
	ServiceID   string    `json:"service_id"`
	Target      string    `json:"target"`
	RequestedAt time.Time `json:"requested_at"`
	// Full: every TCP port (LANRequests.Check). Urgent: somebody opened the device and waits.
	Full   bool `json:"full,omitempty"`
	Urgent bool `json:"urgent,omitempty"`
}

type DiscoveryRequest struct {
	RequestedAt time.Time `json:"requested_at"`
	Warm        bool      `json:"warm"`
}

// WakeRequest asks the publishing machine to send a Wake-on-LAN magic packet to MAC on the LAN of Target.
type WakeRequest struct {
	ServiceID   string    `json:"service_id"`
	MAC         string    `json:"mac"`
	Target      string    `json:"target"`
	RequestedAt time.Time `json:"requested_at"`
	// Ports are the service's TCP ports, tried besides the common ones to see whether the device came on.
	Ports []int `json:"ports"`
}

// MaxWakePorts bounds WakeRequest.Ports.
const MaxWakePorts = 16

// WakeReport is what became of a WakeRequest: the device answered or not, or why no packet was sent.
type WakeReport struct {
	ServiceID   string    `json:"service_id"`
	RequestedAt time.Time `json:"requested_at"`
	Answered    bool      `json:"answered"`
	Error       string    `json:"error,omitempty"`
}

// The states of a WakeState.
const (
	WakeWaiting  = "waiting"
	WakeOn       = "on"
	WakeNoAnswer = "no_answer"
	WakeNotSent  = "not_sent" // Error says why, when the machine could tell
)

type WakeState struct {
	RequestedAt time.Time `json:"requested_at"`
	State       string    `json:"state"`
	Error       string    `json:"error,omitempty"`
}

// ExitNode is the body and answer of PUT /v1/machines/{machine_id}/exit-node.
type ExitNode struct {
	Offered bool `json:"offered"`
}

// ParseTarget reads what a user publishes (`pb service publish <machine> <port|ip|host|cidr>`, a recipe's
// services target): a port number, a CIDR, an IP literal or a DNS name. The target comes back canonical.
func ParseTarget(s string) (kind string, port int, target string, err error) {
	switch {
	case s != "" && strings.Trim(s, "0123456789") == "":
		n, e := strconv.Atoi(s)
		if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != s {
			return "", 0, "", ErrInvalid
		}
		return KindPort, n, "", nil
	case strings.Contains(s, "/"):
		target, err = CanonicalSubnet(s)
		return KindSubnet, 0, target, err
	default:
		target, err = CanonicalHost(s)
		return KindHost, 0, target, err
	}
}

// CanonicalHost checks a host target: an IP literal (no zone) or a DNS name of two or more labels.
func CanonicalHost(s string) (string, error) {
	if s == "" || len(s) > 253 {
		return "", ErrInvalid
	}
	if a, e := netip.ParseAddr(s); e == nil {
		if a.Zone() != "" {
			return "", ErrInvalid
		}
		if _, refused := lanaddr.Blocked(a); refused {
			return "", ErrTargetRefused
		}
		return a.Unmap().String(), nil
	}
	name := strings.TrimSuffix(strings.ToLower(s), ".")
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if !validDNSLabel(l) {
			return "", ErrInvalid
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return "", ErrInvalid // 10.0.0.300 and the like: neither an address nor a name
	}
	if len(labels) < 2 || last == "local" || last == "lan" || last == "localhost" {
		return "", ErrTargetRefused // hints only: never resolved through Paperboat
	}
	return name, nil
}

// CanonicalSubnet checks a subnet target: a canonical CIDR, IPv4 /16-/32 or IPv6 /48-/128, outside blocked ranges.
func CanonicalSubnet(s string) (string, error) {
	p, e := netip.ParsePrefix(s)
	if e != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() || p.Masked() != p || p.String() != s {
		return "", ErrInvalid
	}
	if (p.Addr().Is4() && p.Bits() < 16) || (p.Addr().Is6() && p.Bits() < 48) {
		return "", ErrInvalid
	}
	if lanaddr.BlockedRange(p) {
		return "", ErrTargetRefused
	}
	return s, nil
}

// PortList is a canonical port set (CanonicalPorts). In JSON it is a list, like [22, 80, "8000-8100", "53/udp"].
type PortList string

func (p PortList) MarshalJSON() ([]byte, error) {
	items := []any{}
	for item := range strings.SplitSeq(string(p), ",") {
		if n, err := strconv.Atoi(item); err == nil {
			items = append(items, n)
		} else if item != "" {
			items = append(items, item)
		}
	}
	return json.Marshal(items)
}

// UnmarshalJSON reads the list; whether its items are ports is CanonicalPorts' to say.
func (p *PortList) UnmarshalJSON(b []byte) error {
	var items []json.RawMessage
	if err := json.Unmarshal(b, &items); err != nil {
		return errPortList
	}
	ports := make([]string, len(items))
	for i, item := range items {
		var n int
		if json.Unmarshal(item, &n) == nil && string(item) != "null" {
			ports[i] = strconv.Itoa(n)
		} else if json.Unmarshal(item, &ports[i]) != nil || ports[i] == "" || strings.Contains(ports[i], ",") {
			return errPortList
		}
	}
	*p = PortList(strings.Join(ports, ","))
	return nil
}

var errPortList = errors.New(`ports is a list, like [22, 80, "8000-8100", "53/udp"]`)

// CanonicalPorts checks a host or subnet service's port set and returns its canonical form: sorted, merged ports
// and ranges like "22,80,8000-8100,53/udp" (TCP ports first, then UDP ones), at most MaxPortRanges ranges and MaxServicePorts ports (one listener each on
// the viewer). "" is no ports yet. There is no "all": every port of a service is known.
func CanonicalPorts(s string) (string, error) {
	spans, e := parsePorts(s)
	if e != nil {
		return "", e
	}
	return formatPorts(spans)
}

// AddPorts returns the canonical union of a port set and more ports.
func AddPorts(set, add string) (string, error) {
	a, e := parsePorts(set)
	if e != nil {
		return "", e
	}
	b, e := parsePorts(add)
	if e != nil {
		return "", e
	}
	return formatPorts(append(a, b...))
}

// RemovePorts returns the canonical port set without the given ports.
func RemovePorts(set, remove string) (string, error) {
	spans, e := parsePorts(set)
	if e != nil {
		return "", e
	}
	cut, e := parsePorts(remove)
	if e != nil {
		return "", e
	}
	for _, c := range cut {
		var kept []portSpan
		for _, sp := range spans {
			if c.udp != sp.udp || c.hi < sp.lo || c.lo > sp.hi {
				kept = append(kept, sp)
				continue
			}
			if sp.lo < c.lo {
				kept = append(kept, portSpan{sp.udp, sp.lo, c.lo - 1})
			}
			if sp.hi > c.hi {
				kept = append(kept, portSpan{sp.udp, c.hi + 1, sp.hi})
			}
		}
		spans = kept
	}
	return formatPorts(spans)
}

type portSpan struct {
	udp    bool
	lo, hi int
}

const udpSuffix = "/" + UDP

func parsePorts(s string) ([]portSpan, error) {
	if s == "" {
		return nil, nil
	}
	if len(s) > maxPortsText {
		return nil, ErrInvalid
	}
	var spans []portSpan
	for _, part := range strings.Split(s, ",") {
		part, udp := strings.CutSuffix(part, udpSuffix)
		lo, hi, ok := strings.Cut(part, "-")
		a, aok := portNumber(lo)
		b, bok := a, aok
		if ok {
			b, bok = portNumber(hi)
		}
		if !aok || !bok || a > b {
			return nil, ErrInvalid
		}
		spans = append(spans, portSpan{udp, a, b})
	}
	return spans, nil
}

func formatPorts(spans []portSpan) (string, error) {
	if len(spans) == 0 {
		return "", nil
	}
	slices.SortFunc(spans, func(x, y portSpan) int {
		if x.udp != y.udp {
			if y.udp {
				return -1
			}
			return 1
		}
		return x.lo - y.lo
	})
	merged := []portSpan{spans[0]}
	for _, sp := range spans[1:] {
		last := &merged[len(merged)-1]
		if sp.udp == last.udp && sp.lo <= last.hi+1 {
			last.hi = max(last.hi, sp.hi)
			continue
		}
		merged = append(merged, sp)
	}
	count := 0
	out := make([]string, len(merged))
	for i, sp := range merged {
		count += sp.hi - sp.lo + 1
		out[i] = strconv.Itoa(sp.lo)
		if sp.hi != sp.lo {
			out[i] += "-" + strconv.Itoa(sp.hi)
		}
		if sp.udp {
			out[i] += udpSuffix
		}
	}
	text := strings.Join(out, ",")
	if len(merged) > MaxPortRanges || count > MaxServicePorts || len(text) > maxPortsText {
		return "", ErrInvalid
	}
	return text, nil
}

func portNumber(s string) (int, bool) {
	n, e := strconv.Atoi(s)
	return n, e == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == s
}

// ValidateServicePublish checks a publish request and returns it canonical: ErrInvalid for a malformed field
// (the message restates the rule), ErrTargetRefused for a blocked target.
func ValidateServicePublish(in ServicePublish) (ServicePublish, error) {
	if !ValidPortName(in.Name) {
		return in, ErrInvalid
	}
	var e error
	switch in.Kind {
	case KindPort:
		if in.Port < 1 || in.Port > 65535 || in.Target != "" || in.On != "" || in.Ports != "" || !slices.Contains([]string{"", ScopeMachine, ScopeTopLevel, ScopeAllMachines}, in.Scope) {
			return in, ErrInvalid
		}
		return in, nil
	case KindHostPort: // the server knows the target of a published host
		if in.Port < 1 || in.Port > 65535 || in.On == "" || in.MachineID == "" || in.Ports != "" || !slices.Contains([]string{"", ScopeMachine, ScopeTopLevel}, in.Scope) {
			return in, ErrInvalid
		}
		if in.Target != "" {
			in.Target, e = CanonicalHost(in.Target)
		}
		return in, e
	case KindHost:
		in.Target, e = CanonicalHost(in.Target)
	case KindSubnet:
		in.Target, e = CanonicalSubnet(in.Target)
	default:
		return in, ErrInvalid
	}
	if e != nil {
		return in, e
	}
	named := in.Scope == "" || in.Scope == ScopeMachine || in.Kind == KindHost && in.Scope == ScopeTopLevel
	if in.Port != 0 || in.On != "" || !named || in.MachineID == "" {
		return in, ErrInvalid
	}
	ports, e := CanonicalPorts(string(in.Ports))
	in.Ports = PortList(ports)
	return in, e
}

// DefaultName is the name a service gets when none is given: the first name hint that makes a label, else
// host-<last octet> for an address, the first label of a DNS name, or net-<a>-<b>-<c>-<d>-<bits> for a range.
func DefaultName(kind, target string, hints []string) string {
	for _, h := range hints {
		if l := hintLabel(h); l != "" {
			return l
		}
	}
	switch kind {
	case KindHost:
		if a, e := netip.ParseAddr(target); e == nil {
			if a.Is4() {
				return "host-" + strconv.Itoa(int(a.As4()[3]))
			}
			b := a.As16()
			return "host-" + strconv.FormatUint(uint64(b[14])<<8|uint64(b[15]), 16)
		}
		if l := hintLabel(target); l != "" {
			return l
		}
		return "host-" + hintLabel(strings.ReplaceAll(target, ".", "-"))
	case KindSubnet:
		return trimLabel("net-" + collapse(strings.NewReplacer(".", "-", ":", "-", "/", "-").Replace(target)))
	}
	return ""
}

// hintLabel makes a service name from a name hint ("Office Printer.local" → "office-printer"), or "".
func hintLabel(h string) string {
	h, _, _ = strings.Cut(strings.ToLower(h), ".")
	var b strings.Builder
	for _, r := range h {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	l := trimLabel(collapse(b.String()))
	if !ValidPortName(l) {
		return ""
	}
	return l
}

func collapse(s string) string {
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

func trimLabel(s string) string {
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.Trim(s, "-")
}

func validDNSLabel(l string) bool {
	if len(l) < 1 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for _, c := range l {
		if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// WebPorts open in a browser: pb and the console offer a link for them, and a service's bare name opens its first one.
var WebPorts = []int{80, 443, 3000, 5000, 5001, 8000, 8080, 8123, 8443, 8888, 9000, 32400}

// WebPortTLS reports whether a web port speaks HTTPS by convention.
func WebPortTLS(port int) bool { return port == 443 || port == 5001 || port == 8443 }

// SplitPorts returns the TCP and the UDP ports of a canonical port set, both without a protocol.
func SplitPorts(set string) (tcp, udp string) {
	var parts [2][]string
	for _, part := range strings.Split(set, ",") {
		if number, isUDP := strings.CutSuffix(part, udpSuffix); isUDP {
			parts[1] = append(parts[1], number)
		} else {
			parts[0] = append(parts[0], part)
		}
	}
	return strings.Join(parts[0], ","), strings.Join(parts[1], ",")
}

// FirstTCPPorts lists up to limit TCP ports of a canonical port set, lowest first.
func FirstTCPPorts(set string, limit int) []int {
	out := []int{}
	spans, err := parsePorts(set)
	if err != nil {
		return out
	}
	for _, s := range spans {
		for port := s.lo; !s.udp && port <= s.hi && len(out) < limit; port++ {
			out = append(out, port)
		}
	}
	return out
}

// UDPPorts writes ports as a UDP port set.
func UDPPorts(ports []int) string {
	out := make([]string, len(ports))
	for i, port := range ports {
		out[i] = strconv.Itoa(port) + udpSuffix
	}
	return strings.Join(out, ",")
}

// HasPort reports whether a canonical port set ("22,80-81"; "" is none yet) includes the TCP port.
func HasPort(set string, port int) bool {
	spans, err := parsePorts(set)
	return err == nil && slices.ContainsFunc(spans, func(s portSpan) bool { return !s.udp && port >= s.lo && port <= s.hi })
}

// DefaultWebPort is the port a service's bare name (<service>.<machine>) opens: its first web port, else 80.
func DefaultWebPort(set string) int {
	for _, port := range WebPorts {
		if HasPort(set, port) {
			return port
		}
	}
	return 80
}

var mdnsType = lazyre.New(`^_[a-z0-9-]{1,15}\._(tcp|udp)$`)

// ValidateDiscoveryReport checks a machine's discovery report and returns it canonical (addresses and MACs in
// their canonical text, published_service_id cleared: the server sets it).
func ValidateDiscoveryReport(in DiscoveryReport) (DiscoveryReport, error) {
	if len(in.Networks) > 0 {
		if in.Used != nil || in.Seen != nil || in.Probe != nil || in.Learned != nil || in.Woke != nil || !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" ||
			len(in.Networks) > MaxNeighbors || slices.ContainsFunc(in.Networks, func(n ServiceNetwork) bool {
			return n.ServiceID == "" || len(n.ServiceID) > 64 || len(n.Network) > maxNetwork || !printable(n.Network)
		}) {
			return in, ErrInvalid
		}
		return in, nil
	}
	if u := in.Used; u != nil {
		if in.Seen != nil || in.Probe != nil || in.Learned != nil || in.Woke != nil || !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" ||
			u.Target == "" || len(u.Target) > maxNameHint || u.Port < 1 || u.Port > 65535 {
			return in, ErrInvalid
		}
		return in, nil
	}
	if seen := in.Seen; seen != nil {
		if in.Probe != nil || in.Learned != nil || in.Woke != nil || !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" || len(seen.Items) > MaxNeighbors {
			return in, ErrInvalid
		}
		items, err := validNeighbors(seen.Items)
		if err != nil {
			return in, err
		}
		checked := *seen
		checked.Items = items
		in.Seen = &checked
		return in, nil
	}
	if l := in.Learned; l != nil {
		mac, ok := hostMAC(l.MAC)
		if !ok || in.Probe != nil || in.Woke != nil || !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" || l.ServiceID == "" || len(l.ServiceID) > 64 || l.Target == "" || len(l.Target) > maxNameHint {
			return in, ErrInvalid
		}
		learned := *l
		learned.MAC = mac
		in.Learned = &learned
		return in, nil
	}
	if w := in.Woke; w != nil {
		if in.Probe != nil || !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" || w.ServiceID == "" || len(w.ServiceID) > 64 || w.RequestedAt.IsZero() ||
			len(w.Error) > maxReportError || !printable(w.Error) || (w.Answered && w.Error != "") {
			return in, ErrInvalid
		}
		return in, nil
	}
	if in.Probe != nil {
		p := in.Probe
		if !in.RequestedAt.IsZero() || in.Items != nil || in.Error != "" || p.ServiceID == "" || len(p.ServiceID) > 64 || p.Target == "" || len(p.Target) > maxNameHint || p.RequestedAt.IsZero() ||
			len(p.OpenPorts) > MaxListedPorts || len(p.OpenUDPPorts) > MaxListedPorts || len(p.Error) > maxReportError || !printable(p.Error) || (p.Error != "" && len(p.OpenPorts)+len(p.OpenUDPPorts) > 0) {
			return in, ErrInvalid
		}
		for _, port := range slices.Concat(p.OpenPorts, p.OpenUDPPorts) {
			if port < 1 || port > 65535 {
				return in, ErrInvalid
			}
		}
		if p.MAC != "" {
			mac, ok := hostMAC(p.MAC)
			if !ok {
				return in, ErrInvalid
			}
			probe := *p
			probe.MAC = mac
			in.Probe = &probe
		}
		return in, nil
	}
	if in.RequestedAt.IsZero() || len(in.Items) > MaxNeighbors || len(in.Error) > maxReportError || !printable(in.Error) {
		return in, ErrInvalid
	}
	if in.Error != "" && len(in.Items) > 0 {
		return in, ErrInvalid
	}
	out, err := validNeighbors(in.Items)
	if err != nil {
		return in, err
	}
	in.Items = out
	return in, nil
}

// neighborSources are where a neighbour or its name was found.
var neighborSources = []string{"arp", "mdns", "ssdp", "dns", "netbios"}

// validNeighbors checks reported neighbours and returns them canonical.
func validNeighbors(items []Neighbor) ([]Neighbor, error) {
	seen := make(map[netip.Addr]bool, len(items))
	out := make([]Neighbor, len(items))
	for i, n := range items {
		a, e := netip.ParseAddr(n.IP)
		if e != nil || a.Zone() != "" || seen[a.Unmap()] || n.LastSeen.IsZero() {
			return nil, ErrInvalid
		}
		a = a.Unmap()
		seen[a] = true
		n.IP, n.PublishedServiceID, n.Name = a.String(), "", ""
		if n.MAC != "" {
			mac, e := net.ParseMAC(n.MAC)
			if e != nil || len(mac) != 6 {
				return nil, ErrInvalid
			}
			n.MAC = mac.String()
		}
		if n.Kind != "" && kindWords[n.Kind] == "" || len(n.Model) > maxNameHint || !printable(n.Model) || len(n.Vendor) > maxVendor || !printable(n.Vendor) || len(n.Names) > MaxNeighborNames || len(n.MDNSServices) > MaxMDNSServices {
			return nil, ErrInvalid
		}
		for _, name := range n.Names {
			if !NameHint(name) {
				return nil, ErrInvalid
			}
		}
		if len(n.Sources) == 0 || len(n.Sources) > len(neighborSources) {
			return nil, ErrInvalid
		}
		for j, s := range n.Sources {
			if !slices.Contains(neighborSources, s) || slices.Contains(n.Sources[:j], s) {
				return nil, ErrInvalid
			}
		}
		for _, m := range n.MDNSServices {
			if !MDNSHint(m) {
				return nil, ErrInvalid
			}
		}
		if n.Names == nil {
			n.Names = []string{}
		}
		if n.MDNSServices == nil {
			n.MDNSServices = []MDNSService{}
		}
		out[i] = n
	}
	return out, nil
}

// hostMAC reads the hardware address of one network card (never zero, broadcast or multicast) in canonical text.
func hostMAC(s string) (string, bool) {
	mac, err := net.ParseMAC(s)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || strings.Trim(mac.String(), "0:") == "" {
		return "", false
	}
	return mac.String(), true
}

// NameHint and MDNSHint report whether a report may carry this name or service: one hint that fails is left out by the
// scanner, because the server refuses the whole report.
func NameHint(name string) bool { return name != "" && len(name) <= maxNameHint && printable(name) }

func MDNSHint(s MDNSService) bool {
	return mdnsType.MatchString(s.Type) && s.Port >= 1 && s.Port <= 65535
}

// ReportText makes an error text one the server takes: one printable line, bounded.
func ReportText(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) && r != utf8.RuneError {
			return r
		}
		return ' '
	}, text)
	return strings.ToValidUTF8(text[:min(len(text), maxReportError)], "")
}

func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
