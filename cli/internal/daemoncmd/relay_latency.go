package daemoncmd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"net"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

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

// watcher measures the relays about every minute, at once on a network change, and keeps a fresh latency for pb relay list.
func (n *nodeLatency) watcher() *netlatency.Watcher {
	return &netlatency.Watcher{
		Wake: n.wake,
		Dial: n.dial,
		Targets: func(ctx context.Context) ([]netlatency.Target, error) {
			nodes, err := n.relays(ctx)
			if err != nil {
				return nil, err
			}
			return n.targets(nodes), nil
		},
		Observe: func(at time.Time, probed []string, measurements []netlatency.Measurement) {
			rtts := make(map[string]time.Duration, len(measurements))
			for _, m := range measurements {
				rtts[m.NodeID] = time.Duration(m.RTTMillis) * time.Millisecond
			}
			n.observe(at, probed, rtts)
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
