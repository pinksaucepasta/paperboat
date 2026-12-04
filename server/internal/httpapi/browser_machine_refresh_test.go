package httpapi

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// A machine refreshing an open stream on its draining carrier keeps it while the route's current decision is the
// same access on the successor carrier; a changed access mode or viewer is denied.
func TestMachineRefreshFollowsSuccessorCarrierOnlyForSameAccess(t *testing.T) {
	now := time.Now().UTC()
	d := connectorprotocol.IngressDecision{Binding: connectorprotocol.IngressBinding{
		EnvironmentID: "env-1", AccountID: "account-1", TunnelID: "tunnel-1", Lifecycle: connectorprotocol.TunnelDurable, ResourceGeneration: 1,
		RouteID: "route-1", RouteGeneration: 1, TargetID: "route-1", TargetGeneration: 1, HostID: "host-1", InstallationGeneration: 1,
		Audience: "private", ConnectionMethod: "edge", Protocol: "http", Hostname: "app.example.test", PathPrefix: "/",
		OriginScheme: "http", OriginAddress: "127.0.0.1:3000", TLSVerification: "not_applicable", PublicationID: "route-1", PublicationGeneration: 1},
		DecisionID: "decision-1", PolicyGeneration: 1, EdgeNodeID: "edge-1", EdgeProcessEpoch: "epoch-1234567890123456789012345678",
		ConnectorID: "connector-1", SessionID: "session-1", ProcessGeneration: 1, ConfigGeneration: 1, AssignmentGeneration: 1,
		PrincipalID: "viewer-1", GrantID: "grant-1", GrantGeneration: 1, Action: "view", IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(5 * time.Second)}
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: "account-1",
		TunnelID: "tunnel-1", ConnectorID: "connector-1", SessionID: "session-1", ProcessGeneration: 1, Generation: 1, RouteID: "route-1", RequestID: "request-1", Kind: "http"}
	successor := d
	successor.Binding.TunnelID, successor.ConnectorID, successor.SessionID, successor.ProcessGeneration, successor.ConfigGeneration = "tunnel-2", "connector-2", "session-2", 2, 2
	successor.DecisionID, successor.IssuedAt, successor.ExpiresAt = "decision-2", now, now.Add(10*time.Second)

	got, err := refreshedMachineDecision(d, successor, open, now)
	if err != nil || got.SessionID != d.SessionID || !got.ExpiresAt.Equal(successor.ExpiresAt) {
		t.Fatalf("successor carrier of the same access: err=%v session=%q", err, got.SessionID)
	}
	for name, mutate := range map[string]func(*connectorprotocol.IngressDecision){
		"access mode": func(x *connectorprotocol.IngressDecision) { x.Binding.Audience = "team" },
		"viewer":      func(x *connectorprotocol.IngressDecision) { x.PrincipalID, x.GrantGeneration = "viewer-2", 2 },
	} {
		next := successor
		mutate(&next)
		if _, err := refreshedMachineDecision(d, next, open, now); !errors.Is(err, connectorprotocol.ErrIngressDenied) {
			t.Fatalf("%s change during the drain: err=%v, want denial", name, err)
		}
	}
}
