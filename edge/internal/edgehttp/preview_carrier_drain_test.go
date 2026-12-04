package edgehttp

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

// drainRoute is a public or private preview route (not an endpoint or runtime route) on server.
func drainRoute(kind string, server *datacarrier.Server) DataCarrierPreviewRoute {
	route := DataCarrierPreviewRoute{RouteID: "preview_01", Hostname: "app.preview.example.test", Kind: kind, EdgeProcessEpoch: "edge_epoch_1", Revision: 1, Server: server}
	if kind == dataCarrierPreviewPrivateRouteKind {
		identity := server.Identity()
		route.AccessMode, route.PreviewID, route.OperationID = "private", "preview_private", "operation_private"
		route.OwnerMachineID, route.OwnerSessionID, route.LeaseGeneration, route.AttachmentGeneration = identity.HostID, "owner_session_1", 1, 1
		route.ConfigContentHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		route.Endpoint, route.ExpiresAt = "https://app.preview.example.test", time.Now().Add(time.Minute)
		route.MachineIdentityPublicKey, route.MachineIdentityThumbprint = "machine-public", "machine-thumbprint"
	}
	return route
}

// drainSetup attaches kind's route on an old carrier, opens a stream lease on it (an open websocket), then attaches
// the same machine's newer carrier. It returns the registry, the old lease's context, the newer and the old carrier.
func drainSetup(t *testing.T, kind string) (*DataCarrierPreviewRegistry, context.Context, *datacarrier.Server, *datacarrier.Server) {
	t.Helper()
	registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "preview.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	oldIdentity := testEdgePreviewIdentity(1, 1)
	oldServer, oldClient := testEdgePreviewCarrierPair(t, oldIdentity)
	t.Cleanup(func() { _ = oldClient.Close() })
	if err := registry.Attach(drainRoute(kind, oldServer)); err != nil {
		t.Fatal(err)
	}
	lease, _, err := NewPreviewCarrierRouteMatcher(registry).Acquire(context.Background(), "app.preview.example.test", "/socket")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	newIdentity := oldIdentity
	newIdentity.ProcessGeneration, newIdentity.Generation = 2, 2
	newServer, newClient := testEdgePreviewCarrierPair(t, newIdentity)
	t.Cleanup(func() { _ = newClient.Close() })
	if err := registry.Attach(drainRoute(kind, newServer)); err != nil {
		t.Fatal(err)
	}
	return registry, lease.Context(), newServer, oldServer
}

// An open stream on a public or private preview's carrier survives the same machine's newer carrier attaching
// (websocket close 1006 on 12-04), and new requests go to the newer carrier.
func TestPreviewOpenStreamSurvivesNewerCarrier(t *testing.T) {
	for _, kind := range []string{dataCarrierPreviewRouteKind, dataCarrierPreviewPrivateRouteKind} {
		t.Run(kind, func(t *testing.T) {
			registry, open, newServer, _ := drainSetup(t, kind)
			select {
			case <-open.Done():
				t.Fatal("the newer carrier cut the open stream on the old one")
			case <-time.After(200 * time.Millisecond):
			}
			if got, ok := registry.Lookup("app.preview.example.test"); !ok || got.Server != newServer {
				t.Fatal("new requests do not go to the newer carrier")
			}
		})
	}
}

// A draining carrier never takes a new request: it is no retry candidate, and it is not put back in service when
// the newer carrier is lost.
func TestPreviewDrainingCarrierTakesNoNewRequest(t *testing.T) {
	registry, open, newServer, oldServer := drainSetup(t, dataCarrierPreviewRouteKind)
	if candidates := registry.candidates("app.preview.example.test"); len(candidates) != 1 || candidates[0].route.Server != newServer {
		t.Fatalf("candidates %d, want only the newer carrier", len(candidates))
	}
	_ = newServer.Close()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := registry.Lookup("app.preview.example.test"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the draining carrier was put back in service")
		}
	}
	if open.Err() != nil {
		t.Fatal("losing the newer carrier cut the old carrier's open stream")
	}
	if err := registry.Attach(drainRoute(dataCarrierPreviewRouteKind, oldServer)); err == nil {
		t.Fatal("the draining carrier was attached again and put back in service")
	}
	if _, ok := registry.Lookup("app.preview.example.test"); ok {
		t.Fatal("the draining carrier serves new requests again")
	}
}

// A withdrawal during the drain closes the live entry and the draining one.
func TestPreviewWithdrawDuringDrainClosesLiveAndDraining(t *testing.T) {
	registry, open, newServer, _ := drainSetup(t, dataCarrierPreviewRouteKind)
	if err := registry.Detach("preview_01", newServer.Identity(), 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup("app.preview.example.test"); ok {
		t.Fatal("the withdrawn route is still served")
	}
	select {
	case <-open.Done():
	case <-time.After(time.Second):
		t.Fatal("the withdrawal left the draining carrier's stream open")
	}
}

// A withdrawal after the live carrier is gone still ends the draining carrier's stream at once, not at the grace.
func TestPreviewWithdrawAfterLiveCarrierLostClosesDraining(t *testing.T) {
	registry, open, newServer, _ := drainSetup(t, dataCarrierPreviewRouteKind)
	_ = newServer.Close()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := registry.Lookup("app.preview.example.test"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lost carrier still serves the route")
		}
	}
	if err := registry.Detach("preview_01", newServer.Identity(), 1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-open.Done():
	case <-time.After(time.Second):
		t.Fatal("the withdrawal left the draining carrier's stream open")
	}
}
