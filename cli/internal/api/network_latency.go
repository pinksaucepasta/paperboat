package api

import (
	"context"
	"net/http"
	"net/url"
)

// MachineLatency is the best connect time a machine measured to one region's edges or relays: the server
// folds a region's nodes into one row per role and never names a node.
type MachineLatency struct {
	Region     string `json:"region"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	SelfHosted bool   `json:"self_hosted"`
	RTTMillis  int64  `json:"rtt_ms"`
}

// MachineLatencies lists the latest best connect times (under two hours old) a machine reported to each region's edges and relays.
func (c *Client) MachineLatencies(ctx context.Context, machineID string) ([]MachineLatency, error) {
	var out struct {
		Items []MachineLatency `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID)+"/network-latency", nil, &out)
	return out.Items, err
}
