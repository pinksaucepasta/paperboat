package daemoncmd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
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

// nodeLatency measures this machine's connect time to its nodes: the relays about every minute, which chooses the home relay
// (tailnet.Authority.SetRelayLatencies), and a workspace's tunnel edges when the worker asks (localapi.Client.Measure). A relay on the
// same machine as an edge is measured once for both.
type nodeLatency struct {
	machineID string
	relays    func(context.Context) ([]tailnet.RegionalNode, error)
	inUse     func() []string // the relays this machine is connected to
	observe   func(time.Time, []string, map[string]time.Duration)
	latest    func() (map[string]time.Duration, time.Time) // the last round observe got
	wake      func() <-chan struct{}
	dial      netlatency.Dial // tests only
	// asked are the nodes the worker asked for last: of a region's relays, the one it asks for anyway is measured.
	asked atomic.Pointer[[]netlatency.Target]
}

// targets are the relays with a TCP endpoint this machine measures: one of each region, in an order that is the machine's own so that
// machines spread over all of them, and those in use.
func (n *nodeLatency) targets(nodes []tailnet.RegionalNode) []netlatency.Target {
	var asked []netlatency.Target
	if last := n.asked.Load(); last != nil {
		asked = *last
	}
	rank := func(id string) string {
		sum := sha256.Sum256([]byte(n.machineID + ":" + id))
		if slices.ContainsFunc(asked, func(t netlatency.Target) bool { return t.NodeID == id }) {
			return "0" + string(sum[:])
		}
		return "1" + string(sum[:])
	}
	inUse, ofRegion := n.inUse(), map[string]string{}
	relays := slices.DeleteFunc(slices.Clone(nodes), func(node tailnet.RegionalNode) bool {
		return !slices.Contains(node.Roles, "relay") || node.NodeID == "" || node.EndpointHost == "" || node.EndpointTCPPort == 0
	})
	for _, node := range relays {
		if best, ok := ofRegion[node.Region]; !ok || cmp.Less(rank(node.NodeID), rank(best)) {
			ofRegion[node.Region] = node.NodeID
		}
	}
	var targets []netlatency.Target
	for _, node := range relays {
		if ofRegion[node.Region] == node.NodeID || slices.Contains(inUse, node.NodeID) {
			targets = append(targets, netlatency.Target{NodeID: node.NodeID, Address: net.JoinHostPort(node.DialHost(), strconv.Itoa(int(node.EndpointTCPPort)))})
		}
	}
	return targets
}

// watcher measures the relays about every minute, at once on a network change, and hands each round to observe and then to report, if
// there is one.
func (n *nodeLatency) watcher(report *netlatency.Reporter) *netlatency.Watcher {
	return &netlatency.Watcher{
		Wake: n.wake,
		Dial: n.dial,
		Targets: func(ctx context.Context) ([]netlatency.Target, error) {
			nodes, err := n.relays(ctx)
			if err != nil {
				if report != nil && ctx.Err() == nil {
					report.Failed("targets", err)
				}
				return nil, err
			}
			return n.targets(nodes), nil
		},
		Observe: func(ctx context.Context, at time.Time, woke bool, probed []string, measurements []netlatency.Measurement) {
			rtts := make(map[string]time.Duration, len(measurements))
			for _, m := range measurements {
				rtts[m.NodeID] = time.Duration(m.RTTMillis) * time.Millisecond
			}
			n.observe(at, probed, rtts)
			if report != nil {
				report.Observe(ctx, at, woke, measurements)
			}
		},
	}
}

// probeMaxAge is how old the last round may be when pb relay list or the worker asks.
const probeMaxAge = 2 * netlatency.WatchInterval

// measure answers the worker: the relays' times of the last round, and those of the nodes it asks for that are not among them, measured now.
func (n *nodeLatency) measure(ctx context.Context, asked []netlatency.Target) []netlatency.Measurement {
	n.asked.Store(&asked)
	rtts, at := n.latest()
	if time.Since(at) > probeMaxAge {
		rtts = nil
	}
	times := make([]netlatency.Measurement, 0, len(rtts)+len(asked))
	for id, rtt := range rtts {
		times = append(times, netlatency.Measurement{NodeID: id, RTTMillis: max(1, rtt.Milliseconds())})
	}
	missing := slices.DeleteFunc(slices.Clone(asked), func(t netlatency.Target) bool { _, known := rtts[t.NodeID]; return known })
	return append(times, netlatency.Measure(ctx, missing, n.dial)...)
}
