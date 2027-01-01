package daemoncmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

func TestRelayTargetsKeepOnlyRelaysWithATCPEndpoint(t *testing.T) {
	latency := &nodeLatency{machineID: "machine_1", inUse: func() []string { return nil }}
	targets := latency.targets([]tailnet.RegionalNode{
		{NodeID: "node_relay", Region: "a", Roles: []string{"relay"}, EndpointHost: "relay.example.test", EndpointTCPPort: 443},
		{NodeID: "node_edge", Region: "b", Roles: []string{"edge"}, EndpointHost: "edge.example.test", EndpointTCPPort: 443},
		{NodeID: "node_both", Region: "c", Roles: []string{"edge", "relay"}, EndpointHost: "2001:db8::1", EndpointTCPPort: 8443},
		{NodeID: "node_no_port", Region: "d", Roles: []string{"relay"}, EndpointHost: "relay2.example.test"},
		{NodeID: "node_no_host", Region: "e", Roles: []string{"relay"}, EndpointTCPPort: 443},
	})
	if len(targets) != 2 || targets[0] != (netlatency.Target{NodeID: "node_relay", Address: "relay.example.test:443"}) || targets[1] != (netlatency.Target{NodeID: "node_both", Address: "[2001:db8::1]:8443"}) {
		t.Fatalf("targets=%+v", targets)
	}
}

// 12 regions of 8 nodes that are a relay and a tunnel edge each: one per region is measured, once for both, plus the
// relays in use, and the worker's question about them dials nothing again.
func TestEveryNodeIsMeasuredOnce(t *testing.T) {
	var nodes []tailnet.RegionalNode
	for i := range 96 {
		nodes = append(nodes, tailnet.RegionalNode{NodeID: fmt.Sprintf("node_%02d", i), Region: fmt.Sprintf("region_%02d", i/8), Roles: []string{"relay"}, EndpointHost: fmt.Sprintf("192.0.2.%d", i+1), EndpointTCPPort: 443})
	}
	dials := make(chan string, 200)
	rtts, at, inUse := map[string]time.Duration(nil), time.Time{}, []string{"node_95", "node_94", ""}
	latency := &nodeLatency{machineID: "machine_1",
		relays:  func(context.Context) ([]tailnet.RegionalNode, error) { return nodes, nil },
		inUse:   func() []string { return inUse },
		observe: func(now time.Time, _ []string, times map[string]time.Duration) { rtts, at = times, now },
		latest:  func() (map[string]time.Duration, time.Time) { return rtts, at },
		dial:    func(_ context.Context, address string) error { dials <- address; return nil },
	}
	// The worker asks first: its edge of each region, and one edge without a relay.
	var edges []netlatency.Target
	for i := 3; i < 96; i += 8 {
		edges = append(edges, netlatency.Target{NodeID: nodes[i].NodeID, Address: nodes[i].EndpointHost + ":443"})
	}
	edges = append(edges, netlatency.Target{NodeID: "edge_alone", Address: "192.0.2.200:7272"})
	if times := latency.measure(t.Context(), edges); len(times) != 13 || len(dials) != 13 {
		t.Fatalf("first question: %d times, %d dials", len(times), len(dials))
	}
	latency.watcher(nil).Once(t.Context())
	if len(rtts) != 14 || len(dials) != 13+14 || rtts["node_95"] == 0 || rtts["node_94"] == 0 {
		t.Fatalf("%d relays measured with %d dials: %v", len(rtts), len(dials)-13, rtts)
	}
	for _, edge := range edges[:12] {
		if rtts[edge.NodeID] == 0 {
			t.Fatalf("%s is measured as an edge, and another relay of its region too", edge.NodeID)
		}
	}
	if times := latency.measure(t.Context(), edges); len(times) != 15 || len(dials) != 13+14+1 {
		t.Fatalf("second question: %d times, %d more dials; only the edge without a relay is new", len(times), len(dials)-27)
	}
	at = at.Add(-2 * probeMaxAge)
	if times := latency.measure(t.Context(), edges); len(times) != 13 {
		t.Fatalf("an old round was used: %v", times)
	}
	// The order is the machine's own.
	inUse = nil
	other := &nodeLatency{machineID: "machine_2", inUse: latency.inUse}
	latency = &nodeLatency{machineID: "machine_1", inUse: latency.inUse}
	if a, b := latency.targets(nodes), other.targets(nodes); len(a) != 12 || len(b) != 12 || slices.Equal(a, b) {
		t.Fatalf("machine_1 measures %v, machine_2 %v", a, b)
	}
}

func TestRelayLatencyReporterPutsMeasurementsForThisMachine(t *testing.T) {
	type put struct {
		Path, Auth string
		Body       struct {
			Relays []struct {
				NodeID string `json:"node_id"`
				RTT    int64  `json:"rtt_ms"`
			} `json:"relays"`
		}
	}
	seen := make(chan put, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got put
		got.Path, got.Auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got.Body)
		seen <- got
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	reporter := newRelayLatencyReporter(server.URL, "machine_1", server.Client().Transport,
		func(context.Context) (config.Credential, error) { return config.Credential{AccessToken: "token"}, nil })
	if err := reporter.Report(t.Context(), []netlatency.Measurement{{NodeID: "node_relay", RTTMillis: 23}}); err != nil {
		t.Fatal(err)
	}
	got := <-seen
	if got.Path != "PUT /v1/machines/machine_1/network-latency" || got.Auth != "Bearer token" || len(got.Body.Relays) != 1 || got.Body.Relays[0].NodeID != "node_relay" || got.Body.Relays[0].RTT != 23 {
		t.Fatalf("request=%+v", got)
	}
}

// A failed round must reach the diagnostics with its stage and cause; it was a bare "skipped" line.
func TestRelayLatencyFailureIsRecordedWithStageAndCode(t *testing.T) {
	faults := make(chan errorreport.Fault, 1)
	defer errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults <- fault })()
	reporter := newRelayLatencyReporter("https://api.example.test", "machine_1", http.DefaultTransport,
		func(context.Context) (config.Credential, error) { return config.Credential{}, nil })
	latency := &nodeLatency{relays: func(context.Context) ([]tailnet.RegionalNode, error) { return nil, tailnet.ErrRegionalAuthority }}
	latency.watcher(reporter).Once(t.Context())
	fault := <-faults
	if fault.Operation != "relay_latency" || fault.Stage != "relay_targets" || fault.Code != "relay_latency_failed" {
		t.Fatalf("fault=%+v", fault)
	}
}
