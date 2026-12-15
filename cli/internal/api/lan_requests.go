package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

// MachineLANRequests is the LAN work the server queued for this machine (topic lan_requests): the latest pending
// discovery request, if any, pending Wake-on-LAN requests and pending common-port checks of published hosts.
type MachineLANRequests struct {
	Discovery *struct {
		RequestedAt time.Time `json:"requested_at"`
		Warm        bool      `json:"warm"`
	} `json:"discovery"`
	Wakes  []MachineWake  `json:"wakes"`
	Probes []MachineProbe `json:"probes"`
}

// MachineProbe asks this machine which common ports (lanscan.ProbePorts) are open on one published host service.
type MachineProbe struct {
	ID     string `json:"id"`
	Target string `json:"target"` // the host service's IP or DNS name
}

// LANProbeReport answers one MachineProbe on the discovery results path; Error is set when the check did not run.
type LANProbeReport struct {
	ProbeID   string `json:"probe_id"`
	OpenPorts []int  `json:"open_ports"`
	Error     string `json:"error,omitempty"`
}

// MachineWake asks this machine to wake the host with MAC; Target is the published service's host (IP or DNS name),
// which picks the network the magic packet goes to.
type MachineWake struct {
	ID     string `json:"id"`
	MAC    string `json:"mac"`
	Target string `json:"target"`
}

// LANDiscoveryReport is the result of the discovery requested at RequestedAt; Error is set when the scan failed.
type LANDiscoveryReport struct {
	RequestedAt time.Time          `json:"requested_at"`
	Items       []lanscan.Neighbor `json:"items"`
	Error       string             `json:"error,omitempty"`
}

func (c *Client) MachineLANRequests(ctx context.Context, operation string) (MachineLANRequests, error) {
	var out MachineLANRequests
	err := c.doWithHeaders(ctx, http.MethodGet, "/v1/runtime-lan-requests", nil, &out, http.Header{"Idempotency-Key": {operation}})
	return out, err
}

// ReportLANDiscovery posts a LANDiscoveryReport or a LANProbeReport: discovery and probe results share one path.
func (c *Client) ReportLANDiscovery(ctx context.Context, operation string, report any) error {
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/runtime-discoveries", report, nil, http.Header{"Idempotency-Key": {operation}})
}

// AckMachineWake reports that the magic packet went out (failure empty) or why it did not.
func (c *Client) AckMachineWake(ctx context.Context, operation, id, failure string) error {
	body := struct {
		Error string `json:"error,omitempty"`
	}{failure}
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/runtime-wakes/"+url.PathEscape(id)+"/ack", body, nil, http.Header{"Idempotency-Key": {operation}})
}
