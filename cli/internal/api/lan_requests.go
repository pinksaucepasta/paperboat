package api

import (
	"context"
	"net/http"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// MachineLANRequests takes the LAN work the server queued for this machine (topic lan_requests): the pending
// discovery, common-port checks of published hosts and Wake-on-LAN packets. Fetching hands the wakes over.
func (c *Client) MachineLANRequests(ctx context.Context, operation string) (wire.LANRequests, error) {
	var out wire.LANRequests
	err := c.doWithHeaders(ctx, http.MethodGet, "/v1/runtime-lan-requests", nil, &out, http.Header{"Idempotency-Key": {operation}})
	return out, err
}

// ReportOwnRelayLatency is ReportRelayLatency by the machine itself, with its runtime identity and proof.
func (c *Client) ReportOwnRelayLatency(ctx context.Context, operation string, relays []RelayLatency) error {
	body := struct {
		Relays []RelayLatency `json:"relays"`
	}{Relays: relays}
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/runtime-relay-latency", body, nil, http.Header{"Idempotency-Key": {operation}})
}

// ReportLANDiscovery posts the result of a discovery or, with report.Probe set, of a common-port check.
func (c *Client) ReportLANDiscovery(ctx context.Context, operation string, report wire.DiscoveryReport) error {
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/runtime-discoveries", report, nil, http.Header{"Idempotency-Key": {operation}})
}

// ReportLANSighting posts what the machine's own scan sees (report.Seen) and reads what the server moved.
func (c *Client) ReportLANSighting(ctx context.Context, operation string, report wire.DiscoveryReport) (wire.SightingAnswer, error) {
	var out wire.SightingAnswer
	err := c.doWithHeaders(ctx, http.MethodPost, "/v1/runtime-discoveries", report, &out, http.Header{"Idempotency-Key": {operation}})
	return out, err
}
