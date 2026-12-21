package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Service kinds and port-service scopes (CONTRACT §0, §2).
const (
	ServiceKindPort   = "port"
	ServiceKindHost   = "host"
	ServiceKindSubnet = "subnet"

	ServiceScopeMachine     = "machine"
	ServiceScopeAllMachines = "all_machines"
	ServiceScopeTopLevel    = "top_level"
)

// PortName names a listed port in the machine-services snapshot: <name>.<alias>.<domain> opens the port.
type PortName struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

// FrontDesk is where an unmatched <name>.<machine>.<domain> goes (default port 80 over http).
type FrontDesk struct {
	Port   int    `json:"port"`
	Scheme string `json:"scheme"`
}

// ServiceCreator is who published a service.
type ServiceCreator struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// Service is a name on a machine for one of its ports, a LAN host or a LAN CIDR.
type Service struct {
	ID           string `json:"id"`
	MachineID    string `json:"machine_id"`
	MachineAlias string `json:"machine_alias"`
	Name         string `json:"name"`
	FQDN         string `json:"fqdn"`
	Kind         string `json:"kind"`
	Scope        string `json:"scope"`
	Port         int    `json:"port,omitempty"`
	Target       string `json:"target,omitempty"`
	Ports        string `json:"ports,omitempty"`
	// PortsChecking is true while the publishing machine tries the common ports of a new host; Ports
	// grows by what answers. Ports is "" (none yet) until a port is detected or added.
	PortsChecking  bool           `json:"ports_checking,omitempty"`
	Address        string         `json:"address,omitempty"`
	MAC            string         `json:"mac,omitempty"`
	CreatedBy      ServiceCreator `json:"created_by"`
	CreatedAt      time.Time      `json:"created_at"`
	Shadowed       bool           `json:"shadowed"`
	CanManage      bool           `json:"can_manage"`
	ReachableByYou bool           `json:"reachable_by_you"`
}

// ServicePublish is the publish request; Port is for kind=port, Target and Ports for the LAN kinds.
type ServicePublish struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Port      int    `json:"port,omitempty"`
	Target    string `json:"target,omitempty"`
	Ports     string `json:"ports,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

// MDNSService is a service type a neighbour announced over mDNS.
type MDNSService struct {
	Type string `json:"type"`
	Port int    `json:"port"`
}

// Neighbor is one device the publishing machine saw on its LAN.
type Neighbor struct {
	IP                 string        `json:"ip"`
	MAC                string        `json:"mac,omitempty"`
	Vendor             string        `json:"vendor,omitempty"`
	Names              []string      `json:"names"`
	Sources            []string      `json:"sources"`
	MDNSServices       []MDNSService `json:"mdns_services"`
	PublishedServiceID string        `json:"published_service_id,omitempty"`
	LastSeen           time.Time     `json:"last_seen"`
}

// Discovery states of a machine's latest LAN scan.
const (
	DiscoveryPending = "pending"
	DiscoveryDone    = "done"
	DiscoveryFailed  = "failed"
)

// Discovered is the latest LAN scan of one machine.
type Discovered struct {
	State       string     `json:"state"`
	RequestedAt time.Time  `json:"requested_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Error       string     `json:"error,omitempty"`
	Warm        bool       `json:"warm"`
	Items       []Neighbor `json:"items"`
}

// ListServices lists the services the viewer may see; machineID narrows it to one machine.
func (c *Client) ListServices(ctx context.Context, machineID string) ([]Service, error) {
	path := "/v1/services"
	if machineID != "" {
		path += "?machine_id=" + url.QueryEscape(machineID)
	}
	var response struct {
		Items []Service `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, path, nil, &response)
	return response.Items, err
}

func (c *Client) PublishService(ctx context.Context, in ServicePublish) (out Service, err error) {
	err = c.do(ctx, http.MethodPost, "/v1/services", in, &out)
	return out, err
}

func (c *Client) RenameService(ctx context.Context, id, name string) (out Service, err error) {
	err = c.do(ctx, http.MethodPatch, "/v1/services/"+url.PathEscape(id), map[string]string{"name": name}, &out)
	return out, err
}

// ChangeServicePorts adds and removes ports of a LAN service and returns it with its new port set.
func (c *Client) ChangeServicePorts(ctx context.Context, id string, add, remove []int) (out Service, err error) {
	body := map[string][]int{}
	if len(add) > 0 {
		body["add_ports"] = add
	}
	if len(remove) > 0 {
		body["remove_ports"] = remove
	}
	err = c.do(ctx, http.MethodPatch, "/v1/services/"+url.PathEscape(id), body, &out)
	return out, err
}

func (c *Client) UnpublishService(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/services/"+url.PathEscape(id), nil, nil)
}

func (c *Client) WakeService(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/services/"+url.PathEscape(id)+"/wake", struct{}{}, nil)
}

// StartDiscovery asks the machine to scan its LAN; the result is read with Discovered.
func (c *Client) StartDiscovery(ctx context.Context, machineID string, warm bool) error {
	return c.do(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/discover", map[string]bool{"warm": warm}, nil)
}

func (c *Client) Discovered(ctx context.Context, machineID string) (out Discovered, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID)+"/discovered", nil, &out)
	return out, err
}

// SetExitOffer offers or withdraws a machine as an exit node.
func (c *Client) SetExitOffer(ctx context.Context, machineID string, offered bool) error {
	return c.do(ctx, http.MethodPut, "/v1/machines/"+url.PathEscape(machineID)+"/exit-node", map[string]bool{"offered": offered}, nil)
}

func (c *Client) GetFrontDesk(ctx context.Context, machineID string) (out FrontDesk, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID)+"/front-desk", nil, &out)
	return out, err
}

func (c *Client) SetFrontDesk(ctx context.Context, machineID string, in FrontDesk) (out FrontDesk, err error) {
	err = c.do(ctx, http.MethodPut, "/v1/machines/"+url.PathEscape(machineID)+"/front-desk", in, &out)
	return out, err
}
