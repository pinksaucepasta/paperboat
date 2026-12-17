package edgehttp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

func pendingTunnelRule(generation uint64, state string) route.RouteRule {
	return route.RouteRule{
		ID: "route_tunnel_01", Revision: generation, Generation: generation,
		RouteID: "route_tunnel_01", RouteGeneration: generation,
		AssignmentID: "operation_1", AssignmentGeneration: 5, ResourceKind: "tunnel", SessionGeneration: 4, AccountID: "account_1", HostID: "machine_1", TunnelID: "tunnel_1", ConnectorSessionID: "session_1", ConnectorProcessGeneration: 2, ConfigGeneration: 3, Node: "edge_1", EdgeProcessEpoch: "epoch_1",
		Kind: route.TunnelHTTPSWSS, Hostname: "tunnel.example.test", Target: "carrier://tunnel_01/route_tunnel_01",
		Protocol: "http", AccessMode: "public", DesiredState: "active", ObservedState: state,
	}
}

func activateTunnelGeneration(t *testing.T, routes *route.Registry, generation uint64, state string) {
	t.Helper()
	if err := routes.StageGeneration(generation, []route.RouteRule{pendingTunnelRule(generation, state)}); err != nil {
		t.Error(err)
		return
	}
	if err := routes.MarkGenerationReady(generation); err != nil {
		t.Error(err)
		return
	}
	if err := routes.ActivateGeneration(context.Background(), generation, time.Second); err != nil {
		t.Error(err)
	}
}

// pendingTunnelPolicy fronts a real reverse proxy (the edge's error handler) whose carrier either answers 200
// or ends the stream before answering, as the device did in panel event D.
func pendingTunnelPolicy(t *testing.T, routes *route.Registry, carrierEOF bool) *Policy {
	t.Helper()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "carrier.invalid"})
	proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if carrierEOF {
			return nil, errors.Join(errors.New("durable data-carrier route transport failed"), io.ErrUnexpectedEOF)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(http.NoBody), Request: r}, nil
	})
	configureProxyDiagnostics(proxy, nil)
	policy, err := New(Config{
		PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes,
	}, proxy)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func serveTunnel(policy *Policy) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "https://tunnel.example.test/", nil)
	request.Host = "tunnel.example.test"
	response := httptest.NewRecorder()
	policy.ServeHTTP(response, request)
	return response
}

// Live N=60 on anvit (2026-11-30): a fresh tunnel's route is still pending while its carrier already serves it;
// holding pending routes refused 46 of 60 new tunnels. A pending route with a healthy carrier is served at once.
func TestPendingTunnelRouteWithHealthyCarrierServes(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	activateTunnelGeneration(t, routes, 1, "pending")
	started := time.Now()
	response := serveTunnel(pendingTunnelPolicy(t, routes, false))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d error=%q", response.Code, response.Header().Get("X-Paperboat-Error"))
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("held %s, a pending route with a healthy carrier must not wait", elapsed)
	}
}

// Panel event D (2026-11-28): the first request to a new tunnel whose route was still pending; the device ended the
// stream (unexpected EOF) and the visitor got 502 upstream_unavailable. It is a tunnel that is starting: retryable 503.
func TestPendingTunnelRouteCarrierEOFAnswersStarting(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	activateTunnelGeneration(t, routes, 1, "pending")
	response := serveTunnel(pendingTunnelPolicy(t, routes, true))
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("X-Paperboat-Error") != "tunnel_starting" || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("status=%d error=%q retry=%q", response.Code, response.Header().Get("X-Paperboat-Error"), response.Header().Get("Retry-After"))
	}
}

// A ready tunnel whose device ends the stream is still a 502: only a starting route is retryable.
func TestReadyTunnelRouteCarrierEOFStaysBadGateway(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	activateTunnelGeneration(t, routes, 1, "ready")
	response := serveTunnel(pendingTunnelPolicy(t, routes, true))
	if response.Code != http.StatusBadGateway || response.Header().Get("X-Paperboat-Error") != "upstream_unavailable" {
		t.Fatalf("status=%d error=%q", response.Code, response.Header().Get("X-Paperboat-Error"))
	}
}

// G-17 (golden 2026-12-17): the machine of a served tunnel stopped. The holder edges kept its route pending and
// answered 503 tunnel_starting for the 10 min its admission lived; another edge answered 404. With the server's offline
// list naming the tunnel, every edge answers 502 upstream_unavailable at once: the lingering route and no route alike.
func TestStoppedTunnelAnswersUpstreamUnavailableOnEveryEdge(t *testing.T) {
	offline := func(host string) bool { return host == "tunnel.example.test" }
	holder := route.NewRegistry("preview.example.test", "runtime.example.test")
	activateTunnelGeneration(t, holder, 1, "pending")
	for name, routes := range map[string]*route.Registry{"holder (route pending, carrier gone)": holder, "other edge (no route)": route.NewRegistry("preview.example.test", "runtime.example.test")} {
		t.Run(name, func(t *testing.T) {
			policy := pendingTunnelPolicy(t, routes, true)
			policy.config.TunnelOffline = offline
			started := time.Now()
			response := serveTunnel(policy)
			elapsed := time.Since(started)
			t.Logf("answered %d %s in %s", response.Code, response.Header().Get("X-Paperboat-Error"), elapsed)
			if response.Code != http.StatusBadGateway || response.Header().Get("X-Paperboat-Error") != "upstream_unavailable" {
				t.Fatalf("status=%d error=%q, want 502 upstream_unavailable", response.Code, response.Header().Get("X-Paperboat-Error"))
			}
			if elapsed > 500*time.Millisecond {
				t.Fatalf("answered after %s, want at once", elapsed)
			}
		})
	}
	// A tunnel the list does not name is still starting where its route is pending.
	policy := pendingTunnelPolicy(t, holder, true)
	policy.config.TunnelOffline = func(string) bool { return false }
	if response := serveTunnel(policy); response.Header().Get("X-Paperboat-Error") != "tunnel_starting" {
		t.Fatalf("an unlisted pending tunnel: %d %q, want tunnel_starting", response.Code, response.Header().Get("X-Paperboat-Error"))
	}
}
