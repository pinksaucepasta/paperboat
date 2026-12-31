package tunnelv1

import (
	"testing"
	"time"
)

// What a temporary tunnel's view says follows its lease first, then what the edges and its machine report.
func TestLeaseViewStates(t *testing.T) {
	const address = "https://a.tunnel.example.test"
	for _, tc := range []struct {
		name                               string
		facts                              leaseFacts
		summary, endpoint                  string
		state, endpointState, showsAddress string
	}{
		{"not every edge serves it", leaseFacts{}, "ready", address, "connecting", "ready", address},
		{"served and ready", leaseFacts{Served: true}, "ready", address, "ready", "ready", address},
		{"served, still pending", leaseFacts{Served: true}, "pending", address, "connecting", "ready", address},
		{"local app stopped", leaseFacts{Served: true}, "origin_unreachable", address, "origin_unavailable", "ready", address},
		{"no address yet", leaseFacts{Served: true}, "ready", "", "connecting", "custom_domain_not_ready", ""},
		{"stopped", leaseFacts{Served: true, EndReason: "stopped"}, "origin_unreachable", address, "stopped", "ended", address},
		{"expired", leaseFacts{EndReason: "expired"}, "ready", address, "expired", "ended", address},
		{"owner lost", leaseFacts{EndReason: "owner_lost"}, "ready", address, "owner_disconnected", "ended", address},
	} {
		view := TunnelView{ID: "tun_1", SummaryCode: tc.summary, StableEndpoint: tc.endpoint}
		tc.facts.describe(&view, nil)
		if view.Lease.State != tc.state || view.SummaryCode != tc.state || view.Lease.EndpointState != tc.endpointState || view.StableEndpoint != tc.showsAddress || view.Domains == nil {
			t.Errorf("%s: state %q endpoint %q address %q domains %v", tc.name, view.Lease.State, view.Lease.EndpointState, view.StableEndpoint, view.Domains)
		}
	}
}

// An ended temporary tunnel says when it ended, not when it was last renewed; a running one has no end.
func TestLeaseViewSaysWhenItEnded(t *testing.T) {
	renewed := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	ended := renewed.Add(time.Hour)
	view := TunnelView{ID: "tun_1"}
	leaseFacts{LastRenewedAt: renewed, EndReason: "stopped", EndedAt: &ended}.describe(&view, nil)
	if view.Lease.EndedAt == nil || !view.Lease.EndedAt.Equal(ended) {
		t.Errorf("ended at %v, want %v", view.Lease.EndedAt, ended)
	}
	leaseFacts{LastRenewedAt: renewed}.describe(&view, nil)
	if view.Lease.EndedAt != nil {
		t.Errorf("a running tunnel ended at %v", view.Lease.EndedAt)
	}
}
