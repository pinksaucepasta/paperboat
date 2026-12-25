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

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// A temporary tunnel's HTTP request is sent only on the exact current decision for its access mode, is metered without
// the decision preface, and gives its capacity back.
func TestBrowserTemporaryTunnelUsesExactDecision(t *testing.T) {
	for _, mode := range []string{"private", "team", "public"} {
		t.Run(mode, func(t *testing.T) { testTemporaryTunnelMeteredDecision(t, mode) })
	}
}

func testTemporaryTunnelMeteredDecision(t *testing.T, mode string) {
	const host = "private.tunnels.example.test"
	const answer = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	defer client.Close()
	defer server.Close()
	_, _, rule := temporaryTunnel(t, server, host, mode)
	_, decision := browserTestMatch()
	b := &decision.Binding
	b.Audience, b.Hostname, b.PublicationID = mode, host, identity.TunnelID
	b.AccountID, b.HostID, b.TunnelID = identity.AccountID, identity.HostID, identity.TunnelID
	b.RouteID, b.RouteGeneration, b.TargetID, b.TargetGeneration = rule.RouteID, rule.RouteGeneration, rule.RouteID, rule.RouteGeneration
	decision.ConnectorID, decision.SessionID = identity.ConnectorID, identity.SessionID
	decision.ProcessGeneration, decision.ConfigGeneration = identity.ProcessGeneration, identity.Generation
	decision.AssignmentGeneration, decision.EdgeNodeID, decision.EdgeProcessEpoch = rule.AssignmentGeneration, rule.Node, rule.EdgeProcessEpoch
	decision.ExpiresAt = time.Now().UTC().Add(4 * time.Second)
	rule.ViewerPolicyGeneration = decision.PolicyGeneration
	switch mode {
	case "team":
		decision.MembershipGeneration = 1
	case "public":
		decision.PrincipalID, decision.GrantID, decision.GrantGeneration, decision.MembershipGeneration = "", "", 0, 0
	}
	if err := decision.Validate(time.Now()); err != nil {
		t.Fatalf("invalid viewer authority fixture: %v", err)
	}
	var current *connectorprotocol.IngressDecision // what the server's public authority answers
	recorder := &ingressUsageRecorder{}
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{IngressLimits: testIngressLimits(1 << 20), Usage: recorder,
		IngressAuthority: func(context.Context, route.RouteRule) (connectorprotocol.IngressDecision, error) {
			if current == nil {
				return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
			}
			return *current, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	state := replicaState(rule, identity.Generation, rule.AssignmentID, "region_01", time.Millisecond, 8)
	state.Engine = true
	if err := registry.AttachReplica(server, "key", "thumb", state); err != nil {
		t.Fatal(err)
	}
	transport, err := NewDataCarrierRouteTransport(DataCarrierRouteTransportConfig{Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	makeRequest := func(d *connectorprotocol.IngressDecision) *http.Request {
		current = d
		c := context.WithValue(ctx, routeMatchContextKey{}, route.RouteMatch{Rule: rule, Host: host})
		if d != nil && mode != "public" {
			c = context.WithValue(c, browserDecisionKey{}, *d)
		}
		return httptest.NewRequest("GET", "https://"+host+"/", nil).WithContext(c)
	}
	wrong := decision
	wrong.Binding.RouteID = "wrong_route"
	expired := decision
	expired.ExpiresAt = time.Now().Add(-time.Second)
	for _, d := range []*connectorprotocol.IngressDecision{nil, &wrong, &expired} {
		if response, err := transport.RoundTrip(makeRequest(d)); err == nil {
			response.Body.Close()
			t.Fatal("unbound decision admitted")
		}
	}
	recorder.mu.Lock()
	rejected := len(recorder.records)
	recorder.mu.Unlock()
	if rejected != 0 {
		t.Fatal("denied request produced usage")
	}
	sent := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		stream, open, err := client.AcceptStream(ctx)
		if err != nil {
			done <- err
			return
		}
		defer stream.Close()
		if mode != "public" {
			got, readErr := connectorprotocol.ReadIngressDecision(stream, time.Now())
			if err = readErr; err == nil {
				err = decision.Authorize(got, open, rule.Node, rule.EdgeProcessEpoch, time.Now())
			}
		}
		if err == nil {
			var request *http.Request
			if request, err = http.ReadRequest(bufio.NewReader(stream)); err == nil {
				var encoded strings.Builder
				err = request.Write(&encoded)
				sent <- encoded.Len()
			}
		}
		if err == nil {
			_, err = io.WriteString(stream, answer)
		}
		done <- err
	}()
	response, err := transport.RoundTrip(makeRequest(&decision))
	if err != nil {
		t.Fatalf("exact decision rejected: %v", err)
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || string(raw) != "ok" {
		t.Fatalf("response %q %v", raw, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	requestBytes := <-sent
	recorder.mu.Lock()
	var upload, download uint64
	for _, record := range recorder.records {
		if record.environment != decision.Binding.EnvironmentID || record.route != decision.Binding.RouteID || record.revision != decision.Binding.RouteGeneration {
			t.Fatal("usage escaped exact temporary tunnel binding")
		}
		upload += record.ingress
		download += record.egress
	}
	recorder.mu.Unlock()
	// The preface is several hundred bytes: the metered upload is the request alone.
	if upload == 0 || upload > uint64(requestBytes)+64 || download != uint64(len(answer)) {
		t.Fatalf("metered application bytes upload=%d (request about %d) download=%d; preface must be excluded", upload, requestBytes, download)
	}
	lease, err := registry.AcquireIngress(ctx, decision)
	if err != nil {
		t.Fatalf("response close retained capacity: %v", err)
	}
	lease.Release()
}
