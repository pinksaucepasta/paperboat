package runtimeattachment

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// PLAN 3a step 4.3: once every edge serves this agent's tunnels, the agent serves each engine
// tunnel's routes on its runtime carrier: a stream the edge opens for the route on that carrier
// reaches the route's origin, and a tunnel the server takes off the engine stops being served.
func TestEngineTunnelRouteRidesOnTheAgentRuntimeCarrier(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "engine-ok") }))
	defer origin.Close()
	const tunnelID, routeID = "tunnel_engine", "route_engine"
	payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":"engine","desired_state":"active","access_mode":"public","stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":%q,"name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":%q,"preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":10000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`, tunnelID, routeID, strings.TrimPrefix(origin.URL, "http://"))
	snapshot, err := hoststate.NewConfigSnapshot(tunnelID, 1, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	var listed atomic.Bool
	listed.Store(true)
	var fetchCount atomic.Int32
	tunnels := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != runtimewire.HostTunnelsPath {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
		}
		fetchCount.Add(1)
		list := []runtimewire.EngineTunnel{}
		if listed.Load() {
			list = append(list, runtimewire.EngineTunnel{TunnelID: tunnelID, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)})
		}
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
	service, edge := startConnectedRuntimeCarrierWith(t, ctx, time.Now().Add(time.Hour), func() int { return http.StatusOK },
		func(a *admission) { a.TunnelEndpointsServed = true }, tunnels)
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{}}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil)}
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(context.Background())
	// Served turns true when the fetch lands, which can be before the edge's carrier registers its hub.
	waitFor(t, ctx, func() bool { hubs, _ := service.Hubs(); return engine.Served(tunnelID) && len(hubs) == 1 })
	hubs, _ := service.Hubs()
	if len(hubs) != 1 {
		t.Fatalf("hubs = %d", len(hubs))
	}
	identity := hubs[0].Identity()
	request := func() (string, error) {
		stream, err := edge.OpenStream(ctx)
		if err != nil {
			return "", err
		}
		defer stream.Close()
		open := connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: routeID, RequestID: "request_" + uuid.NewString(), Kind: "https"}
		if err := connectorprotocol.WriteStreamOpen(stream, open); err != nil {
			return "", err
		}
		if _, err := io.WriteString(stream, "GET / HTTP/1.1\r\nHost: brave-blue-beacon-0421.tunnel.example.test\r\nConnection: close\r\n\r\n"); err != nil {
			return "", err
		}
		response, err := http.ReadResponse(bufio.NewReader(stream), nil)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return string(body), err
	}
	if body, err := request(); err != nil || body != "engine-ok" {
		t.Fatalf("engine route through the runtime carrier: %q %v", body, err)
	}
	// The edge marks the route ready only after its readiness probe is acknowledged with one byte.
	// The probe's kind is the one the real edge sends (recorded by the tunnel module's
	// TestEngineRouteGoesReadyThroughTheRealEdgeCarrier). Round 23: unanswered, so no engine route
	// was ever observed ready.
	recorded, err := os.ReadFile("../../../../shared/runtimeattachment/testdata/engine_probe_open.json")
	if err != nil {
		t.Fatal(err)
	}
	var edgeProbe struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(recorded, &edgeProbe); err != nil || edgeProbe.Kind == "" {
		t.Fatalf("recorded edge probe: %v", err)
	}
	probe, err := edge.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	open := connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: routeID, RequestID: "request_" + uuid.NewString(), Kind: edgeProbe.Kind}
	if err := connectorprotocol.WriteStreamOpen(probe, open); err != nil {
		t.Fatal(err)
	}
	ack := make([]byte, 1)
	if _, err := io.ReadFull(probe, ack); err != nil || ack[0] != 1 {
		t.Fatalf("readiness probe not acknowledged: %v %v", ack, err)
	}
	_ = probe.Close()
	// The server takes the tunnel off the engine (served flag unchanged, list empty): after the next
	// fetch the route is not served and Served reports false.
	listed.Store(false)
	before := fetchCount.Load()
	engine.refresh(ctx, true)
	engine.hold(ctx)
	engine.reconcile(ctx, hubs)
	if fetchCount.Load() == before || engine.Served(tunnelID) {
		t.Fatal("tunnel still served after leaving the engine list")
	}
	if body, err := request(); err == nil && body == "engine-ok" {
		t.Fatal("route still forwarded after its tunnel left the engine")
	}
}

func waitFor(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal("condition not reached")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// PLAN 3a step 4.4: a public TCP route on the engine gets the edge's tcp_public stream with no
// decision preface and reaches its tcp origin; on a private engine tunnel a plain stream (no
// browser decision) is refused before the origin.
func TestEngineTunnelServesPublicTCPAndRefusesPlainStreamsOnPrivateTunnels(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	tcpOrigin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpOrigin.Close()
	go func() {
		for {
			c, err := tcpOrigin.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	var httpHits atomic.Int32
	httpOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { httpHits.Add(1) }))
	defer httpOrigin.Close()
	route := func(id, protocol, scheme, address string) string {
		match := `"match_type":"catch_all"`
		if protocol == "tcp" { // the one snapshot validator requires a public tcp route to be a managed name
			match = `"match_type":"managed_exact","match_hostname":"brave-blue-beacon-0421.tunnel.example.test"`
		}
		return fmt.Sprintf(`{"id":%q,"name":%q,"protocol":%q,`+match+`,"path_prefix":null,"origin_scheme":%q,"origin_address":%q,"preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":10000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}`, id, id, protocol, scheme, address)
	}
	tunnel := func(id, access, routes string) runtimewire.EngineTunnel {
		payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":%q,"desired_state":"active","access_mode":%q,"stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[%s]}`, id, id, access, routes)
		snapshot, err := hoststate.NewConfigSnapshot(id, 1, []byte(payload))
		if err != nil {
			t.Fatal(err)
		}
		return runtimewire.EngineTunnel{TunnelID: id, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)}
	}
	list := []runtimewire.EngineTunnel{
		tunnel("tunnel_tcp", "public", route("route_tcp", "tcp", "tcp", tcpOrigin.Addr().String())),
		tunnel("tunnel_private", "private", route("route_private", "http", "http", strings.TrimPrefix(httpOrigin.URL, "http://"))+","+route("route_ptcp", "tcp_private", "tcp", tcpOrigin.Addr().String())),
	}
	tunnels := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
	service, edge := startConnectedRuntimeCarrierWith(t, ctx, time.Now().Add(time.Hour), func() int { return http.StatusOK },
		func(a *admission) { a.TunnelEndpointsServed = true }, tunnels)
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{}}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil)}
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(context.Background())
	waitFor(t, ctx, func() bool {
		hubs, _ := service.Hubs()
		return engine.Served("tunnel_tcp") && engine.Served("tunnel_private") && len(hubs) == 1
	})
	hubs, _ := service.Hubs()
	identity := hubs[0].Identity()
	open := func(routeID, kind string) io.ReadWriteCloser {
		stream, err := edge.OpenStream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		o := connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: routeID, RequestID: "request_" + uuid.NewString(), Kind: kind}
		if err := connectorprotocol.WriteStreamOpen(stream, o); err != nil {
			t.Fatal(err)
		}
		return stream
	}
	tcp := open("route_tcp", "tcp_public")
	if _, err := io.WriteString(tcp, "ping"); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(tcp, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("public TCP through the engine: %q %v", echo, err)
	}
	_ = tcp.Close()
	// A private TCP stream (opened by the edge for an authorized accessor grant) reaches its origin.
	private := open("route_ptcp", "tcp_private")
	if _, err := io.WriteString(private, "pong"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(private, echo); err != nil || string(echo) != "pong" {
		t.Fatalf("private TCP through the engine: %q %v", echo, err)
	}
	_ = private.Close()
	plain := open("route_private", "https")
	_, _ = io.WriteString(plain, "GET / HTTP/1.1\r\nHost: brave-blue-beacon-0421.tunnel.example.test\r\nConnection: close\r\n\r\n")
	if response, err := http.ReadResponse(bufio.NewReader(plain), nil); err == nil {
		response.Body.Close()
		t.Fatalf("a plain stream on a private engine tunnel got %d", response.StatusCode)
	}
	if httpHits.Load() != 0 {
		t.Fatal("a plain stream on a private engine tunnel reached the origin")
	}
}

type proberFunc func(context.Context, hoststate.TunnelConfigRoute) error

func (f proberFunc) ProbeOrigin(ctx context.Context, route hoststate.TunnelConfigRoute) error {
	return f(ctx, route)
}

// A probe never dials another device for a tunnel that cannot serve one.
func TestEngineTunnelProbesAnotherDeviceOnlyForAServiceOrPrivateTCP(t *testing.T) {
	dialed := false
	engine := &EngineTunnels{Prober: proberFunc(func(context.Context, hoststate.TunnelConfigRoute) error { dialed = true; return nil })}
	for _, c := range []struct {
		protocol, scheme, address string
		want                      bool
	}{
		{"http", "http", "192.168.31.20:8000", false}, {"http", "https", "nas.example.test:443", false}, {"tcp", "tcp", "192.168.31.20:22", false},
		{"tls", "tcp", "192.168.31.20:443", false}, {"tcp_private", "tcp", "192.168.31.20:22", true}, {"http", "http", "localhost:3000", true},
		{"http", "unix", "/run/app.sock", true}, {"http", "file", "0123456789abcdef", true},
	} {
		dialed = false
		err := engine.ProbeOrigin(t.Context(), hoststate.TunnelConfigRoute{ID: "route_1", Protocol: c.protocol, OriginScheme: c.scheme, OriginAddress: c.address})
		if dialed != c.want || errors.Is(err, tunnelmanager.ErrOriginBlocked) == c.want {
			t.Errorf("%s %s://%s: dialed=%v err=%v", c.protocol, c.scheme, c.address, dialed, err)
		}
	}
	for address, want := range map[string]bool{"192.168.31.20:8000": true, "nas.example.test:443": true, "169.254.169.254:80": false} {
		dialed = false
		_ = engine.ProbeOrigin(t.Context(), hoststate.TunnelConfigRoute{ID: "route_1", Protocol: "http", OriginScheme: "http", OriginAddress: address, ServiceID: "pn_nas"})
		if dialed != want {
			t.Errorf("a service at %s: dialed=%v", address, dialed)
		}
	}
}

// PLAN 3a step 5: the agent probes each engine tunnel route's local app and reports a stopped one
// as unreachable on the server's origin-health path, so `pb tunnel status` can name it.
func TestEngineTunnelReportsAStoppedOriginAsUnreachable(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	stopped, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := stopped.Addr().String()
	_ = stopped.Close() // nothing listens: every probe is refused
	const tunnelID, routeID = "tunnel_down", "route_down"
	payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":"down","desired_state":"active","access_mode":"public","stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":%q,"name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":%q,"preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":1000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`, tunnelID, routeID, address)
	snapshot, err := hoststate.NewConfigSnapshot(tunnelID, 1, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan runtimewire.OriginHealthRequest, 4)
	server := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case runtimewire.HostTunnelsPath:
			list := []runtimewire.EngineTunnel{{TunnelID: tunnelID, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)}}
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
		case runtimewire.HostTunnelOriginHealthPath:
			var report runtimewire.OriginHealthRequest
			_ = json.NewDecoder(request.Body).Decode(&report)
			reports <- report
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
	})
	service, _ := startConnectedRuntimeCarrierWith(t, ctx, time.Now().Add(time.Hour), func() int { return http.StatusOK },
		func(a *admission) { a.TunnelEndpointsServed = true }, server)
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{}}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil), originInterval: 20 * time.Millisecond}
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(context.Background())
	select {
	case report := <-reports:
		if len(report.Routes) != 1 || report.Routes[0].TunnelID != tunnelID || report.Routes[0].RouteID != routeID || report.Routes[0].State != "unreachable" || report.Routes[0].Code != "refused" {
			t.Fatalf("origin health report = %+v", report)
		}
	case <-ctx.Done():
		t.Fatal("a stopped origin was never reported")
	}
}

// An app that redirects to HTTPS behind a tunnel loops the browser; the edge shows the loop page and
// the agent reports it as the route's origin health (rate-limited), so `pb tunnel status` names it.
func TestEngineTunnelReportsAnOriginRedirectLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const host = "brave-blue-beacon-0421.tunnel.example.test"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	}))
	defer origin.Close()
	const tunnelID, routeID = "tunnel_loop", "route_loop"
	payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":"loop","desired_state":"active","access_mode":"public","stable_endpoint":"https://%s","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":%q,"name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":%q,"preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":1000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`, tunnelID, host, routeID, origin.Listener.Addr().String())
	snapshot, err := hoststate.NewConfigSnapshot(tunnelID, 1, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan runtimewire.OriginHealthRequest, 4)
	server := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case runtimewire.HostTunnelsPath:
			list := []runtimewire.EngineTunnel{{TunnelID: tunnelID, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)}}
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
		case runtimewire.HostTunnelOriginHealthPath:
			var report runtimewire.OriginHealthRequest
			_ = json.NewDecoder(request.Body).Decode(&report)
			reports <- report
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
	})
	service, _ := startConnectedRuntimeCarrierWith(t, ctx, time.Now().Add(time.Hour), func() int { return http.StatusOK },
		func(a *admission) { a.TunnelEndpointsServed = true }, server)
	transport := &tunnelmanager.OriginHTTPTransport{}
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: transport}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil)}
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(context.Background())
	for !engine.Served(tunnelID) {
		select {
		case <-ctx.Done():
			t.Fatal("tunnel never served")
		case <-time.After(20 * time.Millisecond):
		}
	}
	var route hoststate.TunnelConfigRoute
	if err := json.Unmarshal([]byte(payload[strings.Index(payload, `[{"id"`)+1:strings.LastIndex(payload, "]")]), &route); err != nil {
		t.Fatal(err)
	}
	for range 3 { // a looping browser: one report, not three
		request := httptest.NewRequest(http.MethodGet, "http://"+host+"/admin", nil)
		request.Header.Set("X-Forwarded-Host", host)
		response, err := transport.RoundTrip(ctx, route, request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	select {
	case report := <-reports:
		if len(report.Routes) != 1 || report.Routes[0].TunnelID != tunnelID || report.Routes[0].RouteID != routeID || report.Routes[0].State != "unreachable" || report.Routes[0].Code != "redirect_loop" {
			t.Fatalf("origin health report = %+v", report)
		}
	case <-ctx.Done():
		t.Fatal("the redirect loop was never reported")
	}
	select {
	case report := <-reports:
		t.Fatalf("a looping browser sent a second report: %+v", report)
	case <-time.After(300 * time.Millisecond):
	}
}

// dev-099c1c94 (2026-10-26): the daemon built EngineTunnels without an origin transport, so every
// engine route was refused and no tunnel was served; Start refuses that configuration.
func TestEngineTunnelsRefuseToStartWithoutAnOriginTransport(t *testing.T) {
	engine := &EngineTunnels{Service: &Service{}}
	if err := engine.Start(t.Context()); err == nil {
		_ = engine.Shutdown(context.Background())
		t.Fatal("engine tunnels started without an origin transport")
	}
}

// a test VM 2026-10-26: `pb tunnel replay` answered inspector_expired on engine tunnels because their
// captures had no replay identity. Each route now carries the route generation the
// server's inspector credential binds.
func TestEngineTunnelRoutesCarryTheirInspectorIdentity(t *testing.T) {
	payload := `{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":"tunnel_cap","generation":2,"name":"cap","desired_state":"active","access_mode":"public","stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":"route_cap","name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":"127.0.0.1:3000","preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":1000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`
	snapshot, err := hoststate.NewConfigSnapshot("tunnel_cap", 2, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := decodeEngineTunnel(runtimewire.EngineTunnel{TunnelID: "tunnel_cap", ConfigGeneration: 2, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload), RouteGenerations: map[string]uint64{"route_cap": 7}})
	if err != nil {
		t.Fatal(err)
	}
	identity := tunnel.capture["route_cap"]
	if identity.ResourceID != "route_cap" || identity.ResourceGeneration != 7 || identity.RouteGeneration != 7 || identity.TargetGeneration != 7 || identity.ExpiresAt.IsZero() {
		t.Fatalf("route inspector identity = %+v", identity)
	}
	// A rename is a new configuration of the same route: restarting the route for it cut its open connections, and its
	// captures stayed bound to the generation before it.
	decode := func(payload string, routeGeneration uint64) engineRouteConfig {
		t.Helper()
		snapshot, err := hoststate.NewConfigSnapshot("tunnel_cap", 3, []byte(strings.Replace(payload, `"generation":2`, `"generation":3`, 1)))
		if err != nil {
			t.Fatal(err)
		}
		next, err := decodeEngineTunnel(runtimewire.EngineTunnel{TunnelID: "tunnel_cap", ConfigGeneration: 3, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload), RouteGenerations: map[string]uint64{"route_cap": routeGeneration}})
		if err != nil {
			t.Fatal(err)
		}
		return next.routeConfig(next.routes[0])
	}
	running := tunnel.routeConfig(tunnel.routes[0])
	if renamed := decode(strings.Replace(payload, `"name":"cap"`, `"name":"renamed"`, 1), 7); !reflect.DeepEqual(running, renamed) {
		t.Fatalf("a rename restarts the route: %+v -> %+v", running, renamed)
	}
	for name, changed := range map[string]engineRouteConfig{
		"origin":     decode(strings.Replace(payload, "127.0.0.1:3000", "127.0.0.1:3001", 1), 7),
		"access":     decode(strings.Replace(payload, `"access_mode":"public"`, `"access_mode":"private"`, 1), 7),
		"generation": decode(payload, 8),
	} {
		if reflect.DeepEqual(running, changed) {
			t.Fatalf("a changed %s does not restart the route", name)
		}
	}
}

// Prod 2026-11-17 (canary-a, then reproduced on a throwaway host): after an in-place update the new
// worker's first round saw served=false; the served flag and its hubs then changed together, the run
// loop's select took the hub wake and dropped the fetch, so the worker registered no engine route and
// every edge stream on its carrier was refused (durable tunnels 502 for minutes, until the 5-minute
// poll). A served change is seen even when only the hub wake was taken.
func TestEngineFetchSeesAServedChangeThatCameWithAHubChange(t *testing.T) {
	var fetch engineFetch
	if !fetch.due(false) {
		t.Fatal("first round does not fetch")
	}
	fetch.done(false)
	// The hub wake was taken, the served wake lost: nothing was asked.
	if !fetch.due(true) {
		t.Fatal("served became true with a hub change and the round does not fetch the tunnel set")
	}
	// A failed fetch is not done: the next round fetches again.
	if !fetch.due(true) {
		t.Fatal("a round after a failed fetch does not fetch")
	}
	fetch.done(true)
	if fetch.due(true) {
		t.Fatal("a hub change alone fetches the tunnel set")
	}
	fetch.ask()
	if !fetch.due(true) {
		t.Fatal("a tunnels event or the poll does not fetch")
	}
}

func TestFetchEngineTunnelsAcceptsLargeList(t *testing.T) {
	const count = 1025
	tunnels := make([]runtimewire.EngineTunnel, count)
	snapshot := json.RawMessage(`{"name":"` + strings.Repeat("x", 16<<10) + `"}`)
	for i := range tunnels {
		tunnels[i] = runtimewire.EngineTunnel{
			TunnelID: fmt.Sprintf("tunnel_%d", i), ConfigGeneration: 1, Snapshot: snapshot,
		}
	}
	body, err := json.Marshal(map[string]any{"data": map[string]any{"tunnels": tunnels}})
	if err != nil || len(body) <= 16<<20 {
		t.Fatalf("fixture length = %d, encoding error = %v", len(body), err)
	}
	service := newRuntimeAttachmentTestService(t, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != runtimewire.HostTunnelsPath {
			return nil, fmt.Errorf("unexpected request path %s", request.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	}))
	got, _, err := service.FetchEngineTunnels(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != count || got[count-1].TunnelID != tunnels[count-1].TunnelID || !bytes.Equal(got[count-1].Snapshot, snapshot) {
		t.Fatal("host did not receive the complete tunnel list")
	}
}

// Each tunnel is served on the edges of its own workspace alone: a team's edge cannot open the machine's other tunnels, whatever id it
// names. When the attachment says that they are on other edges, the list is fetched again.
func TestATunnelIsServedOnItsOwnEdgesOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	wake := make(chan struct{}, 1)
	list := []runtimewire.EngineTunnel{}
	assign := func(edges map[string][]string) {
		mu.Lock()
		defer mu.Unlock()
		list = list[:0]
		for id, nodes := range edges {
			payload := fmt.Sprintf(`{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":%q,"generation":1,"name":"engine","desired_state":"active","access_mode":"public","stable_endpoint":"https://%s.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":%q,"name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":"127.0.0.1:9","preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":10000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`, "tunnel_"+id, id, "route_"+id)
			snapshot, err := hoststate.NewConfigSnapshot("tunnel_"+id, 1, []byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			list = append(list, runtimewire.EngineTunnel{TunnelID: "tunnel_" + id, EdgeNodeIDs: nodes, ConfigGeneration: 1, ConfigContentHash: snapshot.ContentHash, Snapshot: json.RawMessage(snapshot.Payload)})
		}
	}
	tunnels := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
	h := startRuntimeCarrier(t, ctx, runtimeCarrierOptions{expiry: time.Now().Add(time.Hour), status: func() int { return http.StatusOK }, confirmActive: true, other: tunnels, wake: wake,
		tweak: func(a *admission) { listNodes(a, "own", "team") }})
	waitHeld(t, h.service, 10*time.Second, func(held map[string]bool) bool { return len(held) == 2 }, "not connected to both edges")
	engine := &EngineTunnels{Service: h.service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{}}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil)}
	defer engine.stopAll()
	hubs, _ := h.service.Hubs()
	var fetch engineFetch
	served := func(hubs []*tunnellease.DataCarrierLeaseHub) string {
		engine.pass(ctx, &fetch, true, hubs)
		var on []string
		for key := range engine.routes {
			node, _ := key.hub.Edge()
			on = append(on, node+" "+key.route)
		}
		slices.Sort(on)
		return strings.Join(on, ", ")
	}
	assign(map[string][]string{"mine": {"own"}, "theirs": {"team"}})
	if got := served(hubs); got != "own route_mine, team route_theirs" {
		t.Fatalf("served %q", got)
	}
	assign(map[string][]string{"mine": {"team"}, "theirs": {"team"}})
	_, changed := h.service.TunnelEndpointsServed()
	h.update(func(a *admission) { a.TunnelEdges = "moved" })
	wake <- struct{}{}
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("other edges in the attachment wake nobody")
	}
	fetch.ask()
	if got := served(hubs); got != "team route_mine, team route_theirs" {
		t.Fatalf("after the move: served %q", got)
	}
}

// The capture setting of a tunnel deleted while this machine was away goes with the next list; every other one stays.
func TestTheCaptureSettingOfADeletedTunnelGoes(t *testing.T) {
	service := newRuntimeAttachmentTestService(t, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		var asked runtimewire.TunnelsRequest
		if err := json.NewDecoder(request.Body).Decode(&asked); err != nil || len(asked.Captured) != 2 {
			return nil, fmt.Errorf("asked about %q: %v", asked.Captured, err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"data":{"tunnels":[],"gone_routes":["route_deleted"]}}`))}, nil
	}))
	store := inspector.NewStore()
	for _, route := range []string{"route_deleted", "route_paused"} {
		if err := store.SetPolicy(route, inspector.ResourcePolicy{Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Inspector: store}}
	engine.labelFailures()
	if !engine.refresh(t.Context(), true) {
		t.Fatal("the list was not taken")
	}
	if left := store.Captured(); len(left) != 1 || left[0] != "route_paused" {
		t.Fatalf("capture settings left: %q", left)
	}
}
