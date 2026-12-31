package edgehttp

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func httpRouteGateway(t *testing.T, ctx context.Context, server *datacarrier.Server, httpDecision connectorprotocol.IngressDecision, refreshFixture ...bool) (*Policy, *DataCarrierRouteRegistry) {
	return gatewayRouteWithAuthority(t, ctx, server, httpDecision, func(_ context.Context, current route.RouteRule) (connectorprotocol.IngressDecision, error) {
		if current.RouteID != httpDecision.Binding.RouteID {
			return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
		}
		d := httpDecision
		if len(refreshFixture) > 0 && refreshFixture[0] {
			d.IssuedAt = time.Now().UTC()
			d.ExpiresAt = d.IssuedAt.Add(10 * time.Second)
		}
		return d, nil
	})
}

// gatewayRouteWithAuthority builds the same test gateway as the HTTP interop test but
// leaves the current public HTTP decision to the caller. The cluster edge
// process uses this hook to read the authority fixture for every ingress;
// httpRouteGateway keeps refreshing its fixture decisions itself.
func gatewayRouteWithAuthority(t *testing.T, ctx context.Context, server *datacarrier.Server, httpDecision connectorprotocol.IngressDecision, authority func(context.Context, route.RouteRule) (connectorprotocol.IngressDecision, error)) (*Policy, *DataCarrierRouteRegistry) {
	rule := replicaRule()
	rule.AccountID = httpDecision.Binding.AccountID
	rule.HostID = httpDecision.Binding.HostID
	rule.TunnelID = httpDecision.Binding.TunnelID
	rule.ConnectorID = httpDecision.ConnectorID
	rule.ConnectorSessionID = httpDecision.SessionID
	rule.ConnectorProcessGeneration = httpDecision.ProcessGeneration
	rule.ConfigGeneration = httpDecision.ConfigGeneration
	rule.ID = httpDecision.Binding.RouteID
	rule.RouteID = httpDecision.Binding.RouteID
	rule.RouteGeneration = 1
	rule.AssignmentID = "assignment_http"
	rule.AssignmentGeneration = httpDecision.AssignmentGeneration
	if rule.AssignmentGeneration == 0 {
		rule.AssignmentGeneration = 1
	}
	rule.Generation = 1
	rule.Revision = 1
	rule.Hostname = httpDecision.Binding.Hostname
	rule.MatchType = route.MatchExact
	rule.PathPrefix = "/"
	rule.Target = rule.RouteID
	rule.Protocol = "http"
	rule.OriginScheme = "http"
	rule.AccessMode = "public"
	rule.DesiredState = "active"
	rule.ObservedState = "ready"
	rule.Node = httpDecision.EdgeNodeID
	rule.EdgeProcessEpoch = httpDecision.EdgeProcessEpoch
	rule.ConfigContentHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{Usage: httpUsage{}, IngressAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.Close() })
	state := replicaState(rule, httpDecision.ConfigGeneration, rule.AssignmentID, "http-edge", time.Millisecond, 4)
	state.RouteIDs = []string{rule.RouteID, "route_tcp"}
	state.HealthyRoutes = []string{rule.RouteID, "route_tcp"}
	state.RouteBindings = []ReplicaRouteBinding{{RouteID: rule.RouteID, AssignmentID: rule.AssignmentID, AssignmentGeneration: rule.AssignmentGeneration, RouteGeneration: 1, ConfigContentHash: rule.ConfigContentHash}, {RouteID: "route_tcp", AssignmentID: rule.AssignmentID, AssignmentGeneration: rule.AssignmentGeneration, RouteGeneration: 1, ConfigContentHash: rule.ConfigContentHash}}
	if err := registry.AttachReplica(server, "http-key", "http-thumb", state); err != nil {
		t.Fatal(err)
	}
	transport, err := NewDataCarrierRouteTransport(DataCarrierRouteTransportConfig{Registry: registry, StreamOpenTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	routes := route.NewRegistry()
	if err := routes.ApplyGeneration(ctx, 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	gateway, err := NewGatewayWithTransports(Config{TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: routes, RequestID: func() string { return "http-request" }}, "127.0.0.1:1", transport)
	if err != nil {
		t.Fatal(err)
	}

	return gateway, registry
}
