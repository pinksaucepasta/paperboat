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
	UDPServices            []MachineServicePort `json:"udp_services"`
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
	UDPServices            []MachineServicePort `json:"udp_services"`
	ExpiresAt              time.Time            `json:"expires_at"`
	// PortNames name listed ports as <name>.<alias>.<domain>; TopLevelNames as <name>.<domain>.
	PortNames     []PortName `json:"port_names"`
	TopLevelNames []PortName `json:"top_level_names"`
	FrontDesk     FrontDesk  `json:"front_desk"`
	// LANServices are the machine's published LAN services the viewer may reach (CONTRACT §2), and ExitNode
	// whether the machine offers itself as an exit node the viewer may use.
	LANServices []LANService `json:"lan_services"`
	ExitNode    bool         `json:"exit_node"`
	// ExitWorkspaces are the workspaces where it does, "personal" or a team.
	ExitWorkspaces []string `json:"exit_workspaces"`
	// BlockedServices names the ones an access rule keeps the viewer from.
	BlockedServices []string `json:"blocked_services"`
}
