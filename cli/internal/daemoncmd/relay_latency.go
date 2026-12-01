package daemoncmd

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

// newRelayLatencyReporter measures this machine's connect time to the relays the account can use
// and reports it for the console's Network section. It runs for the daemon's lifetime and a failed
// round never affects local access.
func newRelayLatencyReporter(serverURL, machineID string, transport http.RoundTripper, credential func(context.Context) (config.Credential, error), relays func(context.Context) ([]tailnet.RegionalNode, error)) *netlatency.Reporter {
	return &netlatency.Reporter{
		Targets: func(ctx context.Context) ([]netlatency.Target, error) {
			nodes, err := relays(ctx)
			if err != nil {
				return nil, err
			}
			return relayTargets(nodes), nil
		},
		Report: func(ctx context.Context, measurements []netlatency.Measurement) error {
			token, err := credential(ctx)
			if err != nil {
				return err
			}
			report := make([]api.RelayLatency, len(measurements))
			for i, measurement := range measurements {
				report[i] = api.RelayLatency{NodeID: measurement.NodeID, RTTMillis: measurement.RTTMillis}
			}
			return api.New(serverURL, token, &http.Client{Transport: transport}).ReportRelayLatency(ctx, machineID, report)
		},
		OnFailure: func(stage string, err error) {
			errorreport.Current().ObserveFailure(context.Background(), "paperboat-daemon", "relay_latency", "relay_"+stage, "relay_latency_failed", err)
		},
	}
}

// relayTargets lists the relays that advertise a TCP endpoint, once each.
func relayTargets(nodes []tailnet.RegionalNode) []netlatency.Target {
	targets := make([]netlatency.Target, 0, len(nodes))
	for _, node := range nodes {
		if !slices.Contains(node.Roles, "relay") || node.NodeID == "" || node.EndpointHost == "" || node.EndpointTCPPort == 0 {
			continue
		}
		targets = append(targets, netlatency.Target{NodeID: node.NodeID, Address: net.JoinHostPort(node.DialHost(), strconv.Itoa(int(node.EndpointTCPPort)))})
	}
	return targets
}

// relayInventoryProbeMaxAge is how old this machine's own relay probes may be when pb relay list asks; older, the
// inventory probes once before answering.
const relayInventoryProbeMaxAge = 2 * netlatency.WatchInterval

// newRelayWatcher probes this machine's relays about every minute and hands each round to observe, which chooses the
// home relay from it (tailnet.Authority.SetRelayLatencies) and keeps a fresh latency for pb relay list.
func newRelayWatcher(relays func(context.Context) ([]tailnet.RegionalNode, error), observe func(time.Time, []string, map[string]time.Duration), wake func() <-chan struct{}) *netlatency.Watcher {
	return &netlatency.Watcher{
		Wake: wake,
		Targets: func(ctx context.Context) ([]netlatency.Target, error) {
			nodes, err := relays(ctx)
			if err != nil {
				return nil, err
			}
			return relayTargets(nodes), nil
		},
		Observe: func(at time.Time, probed []string, measurements []netlatency.Measurement) {
			rtts := make(map[string]time.Duration, len(measurements))
			for _, m := range measurements {
				rtts[m.NodeID] = time.Duration(m.RTTMillis) * time.Millisecond
			}
			observe(at, probed, rtts)
		},
	}
}
