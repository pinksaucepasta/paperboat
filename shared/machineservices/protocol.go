// Package machineservices defines machine-service discovery and policy wire contracts.
package machineservices

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const MaxServices = 64

// MaximumReportGap is the longest an unchanged online host goes between two reports of its services: they ride on its
// runtime observation, sent on a change and otherwise on a one-hour heartbeat jittered to 30-90 minutes
// (cli/internal/hostruntime/runtime/runtime_observation.go). The server's snapshot lease must outlive it.
const MaximumReportGap = 90 * time.Minute

var ErrInvalid = errors.New("invalid machine service request")

type Port struct {
	Port          int    `json:"port"`
	AddressFamily string `json:"address_family"`
}
type PublishedPort struct {
	Port          int    `json:"port"`
	AddressFamily string `json:"address_family"`
	BrowserURL    string `json:"browser_url,omitempty"`
}
type Snapshot struct {
	Schema                 string    `json:"schema"`
	InstallationGeneration int64     `json:"installation_generation"`
	BootID                 string    `json:"boot_id"`
	StartedAt              time.Time `json:"started_at"`
	Generation             int64     `json:"generation"`
	Services               []Port    `json:"services"`
	// UDPServices are the machine's UDP ports, kept apart because everything a browser does concerns TCP ports only.
	UDPServices []Port `json:"udp_services"`
}
type Policy struct {
	Schema              string `json:"schema"`
	MachineID           string `json:"machine_id"`
	Generation          int64  `json:"generation"`
	PersonalAutoEnabled bool   `json:"personal_auto_enabled"`
}
type PolicyUpdate struct {
	ExpectedGeneration  int64 `json:"expected_generation"`
	PersonalAutoEnabled bool  `json:"personal_auto_enabled"`
}
type RuntimePolicy struct {
	Generation                int64  `json:"generation"`
	AutomaticDiscoveryEnabled bool   `json:"automatic_discovery_enabled"`
	ExplicitPorts             []Port `json:"explicit_ports"`
}

func (p Port) Address() string {
	h := "127.0.0.1"
	if p.AddressFamily == "ipv6" {
		h = "::1"
	}
	return net.JoinHostPort(h, strconv.Itoa(p.Port))
}

// AutomaticPort reports whether default private access (automatic discovery) covers a port: 80, 443 and 1024
// and above, whichever OS user listens. Other ports below 1024 (22, 25, ...) need an explicit allow. shared/policy.DefaultPrivatePorts
// and the SQL function machine_service_authorities state the same set.
func AutomaticPort(port int) bool {
	return port == 80 || port == 443 || (port >= 1024 && port <= 65535)
}
func ValidPort(p Port) bool {
	return p.Port > 0 && p.Port <= 65535 && (p.AddressFamily == "ipv4" || p.AddressFamily == "ipv6")
}

// Protocols of a private port. An access rule names a port, so it covers both.
const (
	TCP = "tcp"
	UDP = "udp"
)

// ParseRoute reads "tcp:22" or "udp:53".
func ParseRoute(route string) (protocol string, port int, err error) {
	protocol, number, _ := strings.Cut(route, ":")
	n, e := strconv.Atoi(number)
	if protocol != TCP && protocol != UDP || e != nil || n < 1 || n > 65535 || route != Route(protocol, n) {
		return "", 0, ErrInvalid
	}
	return protocol, n, nil
}

// Route is the route ID of a private port.
func Route(protocol string, port int) string { return protocol + ":" + strconv.Itoa(port) }

// ClientUDPPort reports a UDP port that programs use to ask others, not to be asked: the system's ephemeral range
// (one socket per DNS lookup or QUIC connection) and local discovery, which only means something on its own network.
// UDP has no listening state, so such a socket looks like a server. WireGuard's port is inside Linux's range. 41642 is
// Paperboat's own (cli/internal/peertransport/mesh listenPort).
func ClientUDPPort(port, ephemeralFrom int) bool {
	switch port {
	case 51820:
		return false
	case 1900, 3702, 5353, 5355, 41642:
		return true
	}
	return port >= ephemeralFrom
}
func ValidateSnapshot(in Snapshot, now time.Time) error {
	if in.Schema != "paperboat.machine-services/v1" || in.InstallationGeneration < 1 || in.Generation < 1 || in.Generation > 9007199254740991 || !ValidBoot(in.BootID) || in.StartedAt.IsZero() || in.StartedAt.After(now.Add(serverclock.Threshold)) || len(in.Services) > MaxServices || len(in.UDPServices) > MaxServices {
		return ErrInvalid
	}
	for _, ports := range [][]Port{in.Services, in.UDPServices} {
		seen := map[int]bool{}
		for _, p := range ports {
			if !ValidPort(p) || seen[p.Port] {
				return ErrInvalid
			}
			seen[p.Port] = true
		}
	}
	return nil
}

type Item struct {
	MachineID              string          `json:"machine_id"`
	Alias                  string          `json:"alias"`
	InstallationGeneration int64           `json:"installation_generation"`
	BootID                 string          `json:"boot_id"`
	PolicyGeneration       int64           `json:"policy_generation"`
	AnnouncementGeneration int64           `json:"announcement_generation"`
	ExpiresAt              time.Time       `json:"expires_at"`
	Services               []PublishedPort `json:"services"`
	UDPServices            []Port          `json:"udp_services"`
	// PortNames are the browser names of this machine's listed ports (<name>.<alias>.<domain>): its own names
	// first, then its workspace's all-machines names of another label. Names grant no access: only listed ports.
	PortNames []PortName `json:"port_names"`
	// TopLevelNames map <name>.<domain> to one of this machine's listed ports. They are PortNames too.
	TopLevelNames []PortName `json:"top_level_names"`
	// FrontDesks are the ones set on this machine, one per workspace of the viewer; without one it is DefaultFrontDesk.
	FrontDesks []WorkspaceFrontDesk `json:"front_desks"`
	// LANServices are the machine's host and subnet services the viewer may reach.
	LANServices []LANService `json:"lan_services"`
	// BlockedServices names the ones a deny rule keeps the viewer from.
	BlockedServices []BlockedService `json:"blocked_services,omitempty"`
	// ExitNode: the machine is offered as an exit node and the viewer may use it.
	ExitNode bool `json:"exit_node"`
	// ExitWorkspaces are the workspaces where it is, "personal" or a team.
	ExitWorkspaces []string `json:"exit_workspaces,omitempty"`
}

// Service name scopes (all_machines is for ports, and a subnet is always machine scope).
const (
	ScopeMachine     = "machine"
	ScopeAllMachines = "all_machines"
	ScopeTopLevel    = "top_level"
)

// DefaultFrontDesk is where an unmatched <name>.<machine>.<domain> goes when the machine sets none.
var DefaultFrontDesk = FrontDesk{Port: 80, Scheme: "http"}

// PortName names a port in one workspace, "personal" or a team.
type PortName struct {
	Name      string `json:"name"`
	Port      int    `json:"port"`
	Workspace string `json:"workspace"`
}

// BlockedService is a service of one workspace that a deny rule keeps the viewer from.
type BlockedService struct {
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
}

// FrontDesk is the port (and scheme) of a machine's reverse proxy, such as Coolify, Traefik or Caddy.
type FrontDesk struct {
	Port   int    `json:"port"`
	Scheme string `json:"scheme"`
}

// WorkspaceFrontDesk is the front desk one workspace set on a machine.
type WorkspaceFrontDesk struct {
	Workspace string `json:"workspace"`
	FrontDesk
}

// ValidPortName reports one lowercase DNS label that is not a number (numeric labels always mean the port).
func ValidPortName(name string) bool {
	if len(name) < 1 || len(name) > 63 || name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	numeric := true
	for _, c := range name {
		if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
		numeric = numeric && c >= '0' && c <= '9'
	}
	return !numeric
}

func ValidFrontDesk(f FrontDesk) bool {
	return f.Port >= 1 && f.Port <= 65535 && (f.Scheme == "http" || f.Scheme == "https")
}

func ValidBoot(s string) bool {
	if len(s) < 16 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}
