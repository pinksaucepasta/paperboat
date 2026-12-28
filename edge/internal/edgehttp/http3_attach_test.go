package edgehttp

import (
	"context"
	"net"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type heldByPeer struct{ names map[string]bool }

func (h heldByPeer) Holders(key string) []string {
	if h.names[key] {
		return []string{"node_peer"}
	}
	return nil
}
func (h heldByPeer) Forward(context.Context, net.Conn, string) error { return forward.ErrNoHolder }

type noDecisions struct{}

func (noDecisions) Snapshot(context.Context) ([]connectorprotocol.IngressDecision, error) {
	return nil, nil
}
func (noDecisions) SnapshotForHost(context.Context, string) ([]connectorprotocol.IngressDecision, error) {
	return nil, nil
}
func (noDecisions) ResolveDecision(_ context.Context, d connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
	return d, nil
}

// A temporary tunnel is ready on a peer while this edge's carrier is still attaching: its HTTP/3 visitors go to the peer until the
// carrier is here. A name no peer holds stays here, to be refused at once.
func TestHTTP3GoesToThePeerThatServesTheName(t *testing.T) {
	const host = "attaching.tunnels.example.test"
	carrier, peer := testEdgeLeaseCarrierPair(t, testEdgeLeaseIdentity(1, 1))
	defer carrier.Close()
	defer peer.Close()
	leases, err := NewRuntimeRouteRegistry(RuntimeRouteRegistryConfig{BaseDomain: "tunnels.example.test", ProcessEpoch: "epoch_0001"})
	if err != nil {
		t.Fatal(err)
	}
	defer leases.Close()
	matcher := NewRuntimeRouteMatcher(leases)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer routes.Close()
	shared := newSharedTLSListener(raw, noDecisions{}, routes, matcher.HasHTTPSHostname, "", matcher.HasHTTPSHostname, nil)
	defer shared.Close()
	if shared.HTTP3Elsewhere(host) {
		t.Fatal("a node that does not forward sent a visitor away")
	}
	shared.SetForwarding(ForwardHooks{Forwarder: heldByPeer{names: map[string]bool{host: true}}})
	if !shared.HTTP3Elsewhere(host) || shared.HTTP3Elsewhere("nobody.tunnels.example.test") {
		t.Fatal("only the name a peer serves goes to the peer")
	}
	if err := leases.Attach(RuntimeRoute{RouteID: "route_attaching", Hostname: host, Kind: runtimewire.RouteKind, EdgeProcessEpoch: "epoch_0001", Revision: 1, AttachmentGeneration: 1, Server: carrier, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if shared.HTTP3Elsewhere(host) || !shared.ServesHTTPS(host) {
		t.Fatal("this node has the carrier and sent the visitor away")
	}
}
