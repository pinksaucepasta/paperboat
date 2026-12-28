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

// newRelayLatencyReporter sends the watcher's rounds to the server for the console's Network section. A failed report
// never affects local access; a failure that lasts is sent as one error report per streak.
func newRelayLatencyReporter(serverURL, machineID string, transport http.RoundTripper, credential func(context.Context) (config.Credential, error)) *netlatency.Reporter {
	return &netlatency.Reporter{
		Report: func(ctx context.Context, measurements []netlatency.Measurement) error {
			token, err := credential(ctx)
			if err != nil {
				return err
			}
			report := make([]api.RelayLatency, len(measurements)) // empty, not null: "no relay answers"
			for i, measurement := range measurements {
				report[i] = api.RelayLatency{NodeID: measurement.NodeID, RTTMillis: measurement.RTTMillis}
			}
			return api.New(serverURL, token, &http.Client{Transport: transport}).ReportRelayLatency(ctx, machineID, report)
		},
		OnFailure: func(stage string, err error, lasting bool) {
			observe := errorreport.Current().ObserveFailure
			if lasting {
				observe = errorreport.Current().CaptureLasting
			}
			observe(context.Background(), "paperboat-daemon", "relay_latency", "relay_"+stage, "relay_latency_failed", err)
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
// home relay from it (tailnet.Authority.SetRelayLatencies) and keeps a fresh latency for pb relay list, and then to
// report, if there is one.
func newRelayWatcher(relays func(context.Context) ([]tailnet.RegionalNode, error), observe func(time.Time, []string, map[string]time.Duration), wake func() <-chan struct{}, report *netlatency.Reporter) *netlatency.Watcher {
	return &netlatency.Watcher{
		Wake: wake,
		Targets: func(ctx context.Context) ([]netlatency.Target, error) {
			nodes, err := relays(ctx)
			if err != nil {
				if report != nil && ctx.Err() == nil {
					report.Failed("targets", err)
				}
				return nil, err
			}
			return relayTargets(nodes), nil
		},
		Observe: func(ctx context.Context, at time.Time, woke bool, probed []string, measurements []netlatency.Measurement) {
			rtts := make(map[string]time.Duration, len(measurements))
			for _, m := range measurements {
				rtts[m.NodeID] = time.Duration(m.RTTMillis) * time.Millisecond
			}
			observe(at, probed, rtts)
			if report != nil {
				report.Observe(ctx, at, woke, measurements)
			}
		},
	}
}
