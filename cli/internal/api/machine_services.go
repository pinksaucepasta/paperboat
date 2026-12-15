package api

import (
	"context"
	"net/http"
	"time"
)

type MachineServicePort struct {
	Port          int    `json:"port"`
	AddressFamily string `json:"address_family"`
	BrowserURL    string `json:"browser_url,omitempty"`
}
type MachineServicesPolicy struct {
	Generation                int64                `json:"generation"`
	AutomaticDiscoveryEnabled bool                 `json:"automatic_discovery_enabled"`
	ExplicitPorts             []MachineServicePort `json:"explicit_ports"`
}
type MachineServicesSnapshot struct {
	Schema                 string               `json:"schema"`
	InstallationGeneration uint64               `json:"installation_generation"`
	BootID                 string               `json:"boot_id"`
	StartedAt              time.Time            `json:"started_at"`
	Generation             uint64               `json:"generation"`
	Services               []MachineServicePort `json:"services"`
}

// MachineServices contains only ports authorized for the authenticated account.
func (c *Client) MachineServices(ctx context.Context) ([]MachineServicesMachine, error) {
	var response struct {
		Items []MachineServicesMachine `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/machine-services", nil, &response)
	return response.Items, err
}

type MachineServicesMachine struct {
	InstallationGeneration int64                `json:"installation_generation"`
	MachineID              string               `json:"machine_id"`
	Alias                  string               `json:"alias"`
	Services               []MachineServicePort `json:"services"`
	ExpiresAt              time.Time            `json:"expires_at"`
	// PortNames name listed ports as <name>.<alias>.<domain>; TopLevelNames as <name>.<domain>.
	PortNames     []PortName `json:"port_names"`
	TopLevelNames []PortName `json:"top_level_names"`
	FrontDesk     FrontDesk  `json:"front_desk"`
	// LANServices are the machine's published LAN services the viewer may reach (CONTRACT §2), and ExitNode
	// whether the machine offers itself as an exit node the viewer may use.
	LANServices []LANService `json:"lan_services"`
	ExitNode    bool         `json:"exit_node"`
}

// LANService is one published LAN service reached through its machine: kind "host" (Target an IP or DNS name,
// Address the server's preferred 127.100.128.x) or "subnet" (Target a CIDR). Ports is the canonical known port set
// ("22,80,8000-8100"; empty: no ports yet).
type LANService struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Ports   string `json:"ports"`
	Address string `json:"address,omitempty"`
}
