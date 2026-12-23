package edgehttp

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

func failoverRoute(server *datacarrier.Server, generation uint64) DataCarrierLeaseRoute {
	return DataCarrierLeaseRoute{RouteID: "route_endpoint", Hostname: "app.tunnels.example.test", Kind: runtimewire.TunnelRouteKind, AccessMode: "public",
		EdgeProcessEpoch: "edge_epoch_1", Revision: 1, Server: server, AttachmentGeneration: generation,
		TunnelID: "tunnel_endpoint", ConfigContentHash: "sha256:hash", Endpoint: "https://app.tunnels.example.test",
		ExpiresAt: time.Now().Add(time.Hour), MachineIdentityPublicKey: "machine_key", MachineIdentityThumbprint: "machine_thumbprint"}
}

// failoverPair attaches the old worker's carrier, then the new worker's: the old one becomes the
// standby. The new worker's connector reads one request and closes (a carrier closing
// mid-request); the old one answers "old". It returns the transport and a channel of the
// requests the old one served.
func failoverPair(t *testing.T) (*DataCarrierLeaseTransport, <-chan string) {
	t.Helper()
	registry, err := NewDataCarrierLeaseRegistry(DataCarrierLeaseRegistryConfig{BaseDomain: "tunnels.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	oldIdentity := testEdgeLeaseIdentity(1, 1)
	newIdentity := testEdgeLeaseIdentity(1, 2)
	newIdentity.SessionID = "session_02"
	oldServer, oldClient := testEdgeLeaseCarrierPair(t, oldIdentity)
	newServer, newClient := testEdgeLeaseCarrierPair(t, newIdentity)
	if err := registry.Attach(failoverRoute(oldServer, 7)); err != nil {
		t.Fatal(err)
	}
	if err := registry.Attach(failoverRoute(newServer, 8)); err != nil {
		t.Fatal(err)
	}
	if got, ok := registry.Lookup("app.tunnels.example.test"); !ok || got.Server != newServer {
		t.Fatal("the newer carrier did not take the route")
	}
	go func() {
		stream, _, err := newClient.AcceptStream(context.Background())
		if err != nil {
			return
		}
		_, _ = http.ReadRequest(bufio.NewReader(stream))
		_ = newClient.Close()
	}()
	oldServed := make(chan string, 4)
	go func() {
		for {
			stream, _, err := oldClient.AcceptStream(context.Background())
			if err != nil {
				return
			}
			go func() {
				_ = serveTestHTTPStream(context.Background(), stream, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					oldServed <- r.Method
					_, _ = io.WriteString(w, "old")
				}), 4096, time.Second)
			}()
		}
	}()
	transport, err := NewDataCarrierLeaseTransport(DataCarrierLeaseTransportConfig{Registry: registry, StreamOpenTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return transport, oldServed
}

// A GET whose carrier closes mid-request is sent once more on the route's other live carrier.
func TestLeaseGetOnAClosingCarrierIsRetriedOnTheOther(t *testing.T) {
	transport, oldServed := failoverPair(t)
	request := httptest.NewRequest(http.MethodGet, "https://app.tunnels.example.test/", nil)
	request.Host = "app.tunnels.example.test"
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("GET on a closing carrier: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "old" {
		t.Fatalf("status %d body %q, want the other carrier's answer", response.StatusCode, body)
	}
	if method := <-oldServed; method != http.MethodGet {
		t.Fatalf("other carrier served %s", method)
	}
}

// A POST already sent on a carrier that then closes is never sent again.
func TestLeasePostOnAClosingCarrierIsNotRetried(t *testing.T) {
	transport, oldServed := failoverPair(t)
	request := httptest.NewRequest(http.MethodPost, "https://app.tunnels.example.test/", strings.NewReader("payment"))
	request.Host = "app.tunnels.example.test"
	if response, err := transport.RoundTrip(request); err == nil {
		_ = response.Body.Close()
		t.Fatalf("POST on a closing carrier answered %d, want the failure", response.StatusCode)
	}
	select {
	case method := <-oldServed:
		t.Fatalf("the POST was sent again (%s) on the other carrier", method)
	case <-time.After(200 * time.Millisecond):
	}
}

// Withdrawing a route that redialed (its standby has the same identity and revision as the live entry) closes the
// live carrier and every standby. Before, the withdrawal matched the standby first and the live carrier kept serving
// the withdrawn route.
func TestLeaseWithdrawAfterRedialClosesLiveCarrier(t *testing.T) {
	registry, err := NewDataCarrierLeaseRegistry(DataCarrierLeaseRegistryConfig{BaseDomain: "tunnels.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	identity := testEdgeLeaseIdentity(1, 1)
	oldServer, _ := testEdgeLeaseCarrierPair(t, identity)
	newServer, _ := testEdgeLeaseCarrierPair(t, identity)
	if err := registry.Attach(failoverRoute(oldServer, 7)); err != nil {
		t.Fatal(err)
	}
	redial := failoverRoute(newServer, 7)
	if err := registry.Attach(redial); err != nil {
		t.Fatal(err)
	}
	if got, ok := registry.Lookup(redial.Hostname); !ok || got.Server != newServer {
		t.Fatal("the redialed carrier did not take the route")
	}
	if err := registry.Detach(redial.RouteID, identity, redial.Revision); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup(redial.Hostname); ok {
		t.Fatal("a withdrawn route is still served by its live carrier")
	}
	if candidates := registry.candidates(redial.Hostname); len(candidates) != 0 {
		t.Fatalf("withdrawn route keeps %d carriers", len(candidates))
	}
}

// After a redial both connections hold the same admission; the replaced connection's own release (its handler
// ending) closes only that connection's standby and never the live carrier, while the live connection's release
// withdraws the route.
func TestLeaseRedialedConnectionReleaseKeepsLiveCarrier(t *testing.T) {
	registry, err := NewDataCarrierLeaseRegistry(DataCarrierLeaseRegistryConfig{BaseDomain: "tunnels.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	identity := testEdgeLeaseIdentity(1, 1)
	oldServer, _ := testEdgeLeaseCarrierPair(t, identity)
	newServer, _ := testEdgeLeaseCarrierPair(t, identity)
	route := failoverRoute(oldServer, 7)
	if err := registry.Attach(route); err != nil {
		t.Fatal(err)
	}
	if err := registry.Attach(failoverRoute(newServer, 7)); err != nil {
		t.Fatal(err)
	}
	admission := datacarrier.ExpectedAdmission{RouteID: route.RouteID, AttachmentGeneration: route.AttachmentGeneration, Identity: identity, RouteRevision: route.Revision, EdgeProcessEpoch: route.EdgeProcessEpoch, RouteKind: route.Kind}
	if err := registry.DetachAdmission(admission, oldServer); err != nil {
		t.Fatal(err)
	}
	if got, ok := registry.Lookup(route.Hostname); !ok || got.Server != newServer {
		t.Fatal("the replaced connection's release withdrew the live carrier")
	}
	if err := registry.DetachAdmission(admission, newServer); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup(route.Hostname); ok {
		t.Fatal("the live connection's release left the route served")
	}
}
