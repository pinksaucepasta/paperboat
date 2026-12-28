package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// The services API speaks shared/machineservices' types.
type (
	PortName       = wire.PortName
	FrontDesk      = wire.FrontDesk
	Service        = wire.Service
	ServicePublish = wire.ServicePublish
	Neighbor       = wire.Neighbor
	Discovered     = wire.Discovery
	LANService     = wire.LANService
	SubnetHost     = wire.SubnetHost
)

// ListServices lists the services the viewer may see, every page; machineID narrows it to one machine.
func (c *Client) ListServices(ctx context.Context, machineID string) ([]Service, error) {
	query := url.Values{"limit": {"200"}}
	if machineID != "" {
		query.Set("machine_id", machineID)
	}
	var all []Service
	for {
		var page struct {
			Items      []Service `json:"items"`
			NextCursor string    `json:"next_cursor"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/services?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.NextCursor == "" || len(page.Items) == 0 {
			return all, nil
		}
		query.Set("cursor", page.NextCursor)
	}
}

// AddSubnetHost gives one host of a published subnet its local address.
func (c *Client) AddSubnetHost(ctx context.Context, id, ip string) (out SubnetHost, err error) {
	err = c.do(ctx, http.MethodPost, "/v1/services/"+url.PathEscape(id)+"/hosts", wire.SubnetHostAdd{IP: ip}, &out)
	return out, err
}

// SubnetHosts lists a published subnet's hosts that have a local address, every page.
func (c *Client) SubnetHosts(ctx context.Context, id string) ([]SubnetHost, error) {
	var all []SubnetHost
	for {
		var page struct {
			Items []SubnetHost `json:"items"`
			Total int          `json:"total"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/services/"+url.PathEscape(id)+"/hosts?limit=200&offset="+strconv.Itoa(len(all)), nil, &page); err != nil {
			return nil, err
		}
		if all = append(all, page.Items...); len(page.Items) == 0 || len(all) >= page.Total {
			return all, nil
		}
	}
}

func (c *Client) PublishService(ctx context.Context, in ServicePublish) (out Service, err error) {
	err = c.do(ctx, http.MethodPost, "/v1/services", in, &out)
	return out, err
}

func (c *Client) RenameService(ctx context.Context, id, name string) (Service, error) {
	return c.changeService(ctx, id, wire.ServiceChange{Name: name})
}

// ChangeServiceTarget moves a published host to another IP address or DNS name and returns it.
func (c *Client) ChangeServiceTarget(ctx context.Context, id, target string) (Service, error) {
	return c.changeService(ctx, id, wire.ServiceChange{Target: target})
}

// ChangeServicePorts adds and removes ports ("22", "8000-8100") of a LAN service and returns it with its new port set.
func (c *Client) ChangeServicePorts(ctx context.Context, id string, add, remove []string) (Service, error) {
	return c.changeService(ctx, id, wire.ServiceChange{AddPorts: add, RemovePorts: remove})
}

func (c *Client) changeService(ctx context.Context, id string, change wire.ServiceChange) (out Service, err error) {
	err = c.do(ctx, http.MethodPatch, "/v1/services/"+url.PathEscape(id), change, &out)
	return out, err
}

func (c *Client) UnpublishService(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/services/"+url.PathEscape(id), nil, nil)
}

func (c *Client) WakeService(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/services/"+url.PathEscape(id)+"/wake", struct{}{}, nil)
}

// StartDiscovery asks the machine to greet and list the hosts of its LAN; the result is read with Discovered.
func (c *Client) StartDiscovery(ctx context.Context, machineID string) error {
	return c.do(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/discover", map[string]bool{"warm": true}, nil)
}

func (c *Client) Discovered(ctx context.Context, machineID string) (out Discovered, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID)+"/discovered", nil, &out)
	return out, err
}

// SetExitOffer offers or withdraws a machine as an exit node.
func (c *Client) SetExitOffer(ctx context.Context, machineID string, offered bool) error {
	return c.do(ctx, http.MethodPut, "/v1/machines/"+url.PathEscape(machineID)+"/exit-node", wire.ExitNode{Offered: offered}, nil)
}

func (c *Client) GetFrontDesk(ctx context.Context, machineID string) (out FrontDesk, err error) {
	err = c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID)+"/front-desk", nil, &out)
	return out, err
}

func (c *Client) SetFrontDesk(ctx context.Context, machineID string, in FrontDesk) (out FrontDesk, err error) {
	err = c.do(ctx, http.MethodPut, "/v1/machines/"+url.PathEscape(machineID)+"/front-desk", in, &out)
	return out, err
}
