package edgehttp

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/quic-go/quic-go/http3"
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

// Roll #9 preview-protocols:apple: a preview was ready on a peer while this edge's carrier was still attaching; TCP
// visitors were forwarded, but the real HTTP/3 handshake here was refused at once (CRYPTO_ERROR 0x150). It now waits
// for the carrier. A name no peer holds, and one that never attaches here, are still refused.
func TestHTTP3HandshakeWaitsForACarrierAPeerAlreadyHolds(t *testing.T) {
	const host = "attaching.tunnels.example.test"
	identity := testEdgePreviewIdentity(1, 1)
	carrier, peer := testEdgePreviewCarrierPair(t, identity)
	defer carrier.Close()
	defer peer.Close()
	previews, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "tunnels.example.test", ProcessEpoch: "epoch_0001"})
	if err != nil {
		t.Fatal(err)
	}
	defer previews.Close()
	matcher := NewPreviewCarrierRouteMatcher(previews)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer routes.Close()
	shared := newSharedTLSListener(raw, noDecisions{}, routes, matcher.HasHTTPSHostname, "", matcher.HasHTTPSHostname, nil, nil)
	defer shared.Close()
	shared.holdableName = func(string) bool { return true }
	shared.SetForwarding(ForwardHooks{Forwarder: heldByPeer{names: map[string]bool{host: true}}})

	if started := time.Now(); shared.AdmitHTTP3("nobody.tunnels.example.test") || time.Since(started) > time.Second {
		t.Fatal("a name no peer holds was admitted, or held the handshake")
	}

	clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
	config := serverTLS.Clone()
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if !shared.AdmitHTTP3(hello.ServerName) {
			return nil, errNotServed
		}
		return nil, nil
	}
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	server := &http3.Server{TLSConfig: http3.ConfigureTLSConfig(config), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
	defer server.Close()
	go server.Serve(packet)

	attached := make(chan error, 1)
	time.AfterFunc(500*time.Millisecond, func() {
		attached <- previews.Attach(DataCarrierPreviewRoute{RouteID: "route_attaching", Hostname: host, Kind: runtimewire.TunnelRouteKind, AccessMode: "public", EdgeProcessEpoch: "epoch_0001", Revision: 1, Server: carrier, TunnelID: "preview_attaching", ExpiresAt: time.Now().Add(time.Minute)})
	})
	clientTLS.ServerName = host
	clientTLS.NextProtos = []string{http3.NextProtoH3}
	transport := &http3.Transport{TLSClientConfig: clientTLS}
	defer transport.Close()
	ctx, cancel := context.WithTimeout(t.Context(), exchangeBudget)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+packet.LocalAddr().String()+"/marker", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatalf("HTTP/3 handshake while the carrier was attaching: %v", err)
	}
	response.Body.Close()
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
}
