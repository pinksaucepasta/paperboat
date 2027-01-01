package tailnet

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// HomeRelayMaxAge is how long one round of this machine's own relay latency probes may choose the home relay. The
// daemon probes about every minute (netlatency.Watcher); older numbers fall back to the per-pair selection.
const HomeRelayMaxAge = 5 * time.Minute

// homeProbes is this machine's own view of its relays: the latest connect time to each relay that answered, and
// the preferred (home) relay chosen from it. Guarded by relayAuthority.mu.
type homeProbes struct {
	rtts      map[string]time.Duration
	at        time.Time
	preferred string
}

// HomeRelay is the relay this machine advertises to its peers as its home.
type HomeRelay struct {
	NodeID, Region string
}

// choosePreferredRelay picks this machine's home relay from its own latency probes: the lowest latency relay that
// answered, except that the previous home is kept while it still answers and the best one is not at least a third
// faster, so two relays of similar latency do not flap.
func choosePreferredRelay(old string, rtts map[string]time.Duration, listed map[string]bool) (string, string) {
	best := ""
	for node, rtt := range rtts {
		if !listed[node] || rtt <= 0 {
			continue
		}
		if best == "" || rtt < rtts[best] || rtt == rtts[best] && node < best {
			best = node
		}
	}
	if best == "" {
		return "", "no_relay_answered"
	}
	if oldRTT, ok := rtts[old]; ok && listed[old] && oldRTT > 0 {
		if best == old || rtts[best] > oldRTT/3*2 {
			return old, "home_kept"
		}
		return best, "lower_latency"
	}
	if old == "" {
		return best, "initial"
	}
	return best, "home_not_answering"
}

// SetRelayLatencies records one round of this machine's own relay latency probes (probed: every relay tried; rtts:
// those that answered) and moves the home relay when they say so. A move is logged with every relay's score, so a
// home that lost fairly can be told apart from one whose probe failed, and is published to the listening engine at
// once: peers learn it from the next renewal.
func (a *Authority) SetRelayLatencies(now time.Time, probed []string, rtts map[string]time.Duration) {
	if a == nil || now.IsZero() {
		return
	}
	a.relay.mu.Lock()
	listed := make(map[string]bool, len(a.relay.nodes))
	for _, node := range a.relay.nodes {
		listed[node.NodeID] = !node.Partial
	}
	old := a.relay.probes.preferred
	if !a.relay.probes.at.IsZero() && now.Sub(a.relay.probes.at) > HomeRelayMaxAge {
		old = "" // too old to hold on to: choose afresh
	}
	preferred, reason := choosePreferredRelay(old, rtts, listed)
	a.setHomeLocked(now, probed, rtts, preferred, reason)
}

// A listening engine's home is where peers find this machine, so it moves less readily than a dialer's choice.
const (
	homeMoveRounds  = 3
	homeMoveSpacing = 5 * time.Minute
)

// SteerHome is SetRelayLatencies for the listening engine. It keeps the present home unless
// choosePreferredRelay names the same other relay for homeMoveRounds rounds in a row, moves at most once per
// homeMoveSpacing, and ignores a round in which no relay answered. The engine is connected to the new home before peers
// hear of it: until then nothing they send there would arrive.
func (a *Authority) SteerHome(ctx context.Context, now time.Time, probed []string, rtts map[string]time.Duration) {
	if a == nil || now.IsZero() {
		return
	}
	a.steerHome(now, probed, rtts, func(nodeID string) error {
		engine := a.listeningEngine()
		if engine == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, regionalProbeTimeout)
		defer cancel()
		return engine.PrepareRelay(ctx, regionalID(nodeID))
	})
}

func (a *Authority) steerHome(now time.Time, probed []string, rtts map[string]time.Duration, connect func(nodeID string) error) {
	current := a.HomeRelay().NodeID
	a.relay.mu.Lock()
	listed := make(map[string]bool, len(a.relay.nodes))
	for _, node := range a.relay.nodes {
		listed[node.NodeID] = !node.Partial
	}
	preferred, reason := choosePreferredRelay(current, rtts, listed)
	if preferred == "" || preferred == current || current == "" {
		a.relay.candidate, a.relay.candidateRounds = "", 0
		if preferred == "" {
			a.relay.mu.Unlock()
			return
		}
	} else {
		if a.relay.candidate != preferred {
			a.relay.candidate, a.relay.candidateRounds = preferred, 0
		}
		a.relay.candidateRounds++
		if a.relay.candidateRounds < homeMoveRounds || !a.relay.movedAt.IsZero() && now.Sub(a.relay.movedAt) < homeMoveSpacing {
			preferred, reason = current, "home_kept"
		} else {
			a.relay.mu.Unlock()
			err := connect(preferred)
			a.relay.mu.Lock()
			if err != nil { // the next round tries again
				preferred, reason = current, "home_kept"
			} else {
				a.relay.movedAt, a.relay.candidate, a.relay.candidateRounds = now, "", 0
			}
		}
	}
	a.setHomeLocked(now, probed, rtts, preferred, reason)
}

// setHomeLocked records a round and publishes a changed preferred relay. a.relay.mu is held and released.
func (a *Authority) setHomeLocked(now time.Time, probed []string, rtts map[string]time.Duration, preferred, reason string) {
	old := a.relay.probes.preferred
	moved := preferred != a.relay.probes.preferred
	a.relay.probes = homeProbes{rtts: maps.Clone(rtts), at: now, preferred: preferred}
	a.relay.mu.Unlock()
	if !moved {
		return
	}
	diagnosticlog.TryInfo("home relay changed", "from", old, "to", preferred, "reason", reason, "scores", relayScores(probed, rtts))
	a.publishHome()
}

// relayScores is each probed relay's connect time, or "failed" for one that did not answer, in node order.
func relayScores(probed []string, rtts map[string]time.Duration) string {
	nodes := slices.Clone(probed)
	for node := range rtts {
		if !slices.Contains(nodes, node) {
			nodes = append(nodes, node)
		}
	}
	slices.Sort(nodes)
	if len(nodes) > MaxRegionalCandidates {
		nodes = nodes[:MaxRegionalCandidates]
	}
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if rtt, ok := rtts[node]; ok {
			parts = append(parts, fmt.Sprintf("%s=%dms", node, rtt.Milliseconds()))
		} else {
			parts = append(parts, node+"=failed")
		}
	}
	return strings.Join(parts, " ")
}

// homeFor is the relay to publish first (the home) among nodes: this machine's preferred relay while its probes are
// fresh and it is listed, otherwise fallback (the per-pair selection), or the first one that carries every connection when that does not.
// A listener has no pair to select for (no fallback): it stays on its home while that is listed. The list's order goes by load, so its
// first relay changes by itself, and during an update the two pb processes of a machine would be homed on different relays.
func (a *Authority) homeFor(nodes []RegionalNode, fallback string) string {
	if a == nil {
		return fallback
	}
	a.relay.mu.Lock()
	home, preferred, at := a.relay.home, a.relay.probes.preferred, a.relay.probes.at
	a.relay.mu.Unlock()
	if fallback == "" {
		if i := slices.IndexFunc(nodes, func(n RegionalNode) bool { return regionalID(n.NodeID) == home }); i >= 0 {
			fallback = nodes[i].NodeID
		}
	}
	if slices.ContainsFunc(nodes, func(n RegionalNode) bool { return n.Partial && (n.NodeID == fallback || fallback == "") }) {
		if i := slices.IndexFunc(nodes, func(n RegionalNode) bool { return !n.Partial }); i >= 0 {
			fallback = nodes[i].NodeID
		}
	}
	if preferred == "" || time.Since(at) > HomeRelayMaxAge {
		return fallback
	}
	for _, n := range nodes {
		if n.NodeID == preferred {
			return preferred
		}
	}
	return fallback
}

// preferredRegion is the region of this machine's fresh preferred relay, or empty.
func (a *Authority) preferredRegion() string {
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	if a.relay.probes.preferred == "" || time.Since(a.relay.probes.at) > HomeRelayMaxAge {
		return ""
	}
	for _, n := range a.relay.nodes {
		if n.NodeID == a.relay.probes.preferred {
			return n.Region
		}
	}
	return ""
}

// RelayLatencies is the latest round of this machine's own relay probes and when it ran (zero before the first).
func (a *Authority) RelayLatencies() (map[string]time.Duration, time.Time) {
	if a == nil {
		return nil, time.Time{}
	}
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	return maps.Clone(a.relay.probes.rtts), a.relay.probes.at
}

// HomeRelay is the relay this machine advertises as its home: the listening engine's home region, or, with no
// listener yet, the fresh preferred relay. Zero when there is none.
func (a *Authority) HomeRelay() HomeRelay {
	if a == nil {
		return HomeRelay{}
	}
	a.mu.Lock()
	var engine *mesh.Server
	if a.server != nil {
		engine = a.server.server
	}
	a.mu.Unlock()
	if engine != nil {
		if home := engine.HomeRegion(); home != 0 {
			a.relay.mu.Lock()
			defer a.relay.mu.Unlock()
			if node, ok := a.relay.nodes[home]; ok {
				return HomeRelay{NodeID: node.NodeID, Region: node.Region}
			}
			return HomeRelay{}
		}
	}
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	if a.relay.probes.preferred == "" || time.Since(a.relay.probes.at) > HomeRelayMaxAge {
		return HomeRelay{}
	}
	for _, n := range a.relay.nodes {
		if n.NodeID == a.relay.probes.preferred {
			return HomeRelay{NodeID: n.NodeID, Region: n.Region}
		}
	}
	return HomeRelay{}
}

// listeningEngine is nil before a listener was started.
func (a *Authority) listeningEngine() *mesh.Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.server == nil {
		return nil
	}
	return a.server.server
}

// publishHome republishes the listening engine's relay regions with the current home first. The regional recovery
// loop publishes the same order on its next sweep; this covers a parked (idle) loop.
func (a *Authority) publishHome() {
	engine := a.listeningEngine()
	if engine == nil {
		return
	}
	a.relay.mu.Lock()
	nodes := make([]RegionalNode, 0, len(a.relay.nodes))
	for _, node := range a.relay.nodes {
		nodes = append(nodes, node)
	}
	fallback := a.relay.node.NodeID
	a.relay.mu.Unlock()
	if len(nodes) == 0 {
		return
	}
	slices.SortFunc(nodes, func(x, y RegionalNode) int { return strings.Compare(x.NodeID, y.NodeID) })
	_ = engine.SetRelayRegions(relayRegionsSelectedFirst(nodes, a.homeFor(nodes, fallback)))
}
