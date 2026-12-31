package tailnet

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=regional-recovery
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=regional-recovery
	"tailscale.com/types/key"
)

// Regional recovery is metadata coordination around magicsock, not a packet
// scheduler. Existing magicsock preference and discovery own all data paths.
const regionalProbeTimeout = 5 * time.Second

// regionalAcknowledgedRouteWait bounds how long a client waits for the peer to acknowledge a
// common relay before it prepares one provisionally. An answering peer acknowledges within a
// relay round trip; a just-paired peer does not answer until its configuration lists this
// endpoint, and waiting the whole probe timeout for it delayed first connections by 5 s.
const regionalAcknowledgedRouteWait = 250 * time.Millisecond
const regionalProbeInterval = 3 * time.Second

// regionalParkedRecheck is how often a parked loop (no bound pair) reads its own relay state to see that the home carrier
// is still connected. Local only; a carrier found down starts the usual repair.
const regionalParkedRecheck = 30 * time.Second

// regionalStaleRetry is how soon recovery looks again after finding no usable relay.
const regionalStaleRetry = time.Second
const regionalDwell = 10 * time.Second

// While no relay answers at all, the selected one stays reported this long after it last did (regionalUnscoredStatus).
const regionalHeardWindow = 8 * time.Second

// A sweep waits for the selected relay between regionalAnswerMin (a lost packet is sent again several times within it) and
// regionalAnswerMax, in between by the time it usually takes (answerTime).
const regionalAnswerMin = 500 * time.Millisecond
const regionalAnswerMax = 2 * time.Second
const regionalShortlist = 4

type RegionalStatus struct {
	NodeID         string
	Region         string
	BackupNodeID   string
	CombinedRTT    time.Duration
	Redundancy     Redundancy
	LocalTransport string
	PeerTransport  string
	Reason         string
	ProbeFailures  map[string]string
}

type relayEngine interface {
	SetRelayRegions([]*tailcfg.DERPRegion) error
	RelayTransport(tailcfg.DERPRegionID) string
	PrepareRelay(context.Context, tailcfg.DERPRegionID) error
	SetPeerRelayRegion(key.NodePublic, tailcfg.DERPRegionID) error
	SendRelayControl(key.NodePublic, tailcfg.DERPRegionID, []byte) error
	// ReSTUN re-learns and re-reports this engine's endpoints.
	ReSTUN(why string)
	// OnNetworkChange calls f on every network change the engine's monitor sees, until the returned function runs.
	OnNetworkChange(f func()) func()
}
type regionalInbound struct {
	region tailcfg.DERPRegionID
	peer   key.NodePublic
	packet []byte
}
type regionalRecovery struct {
	authority *Authority
	wake      chan struct{} // the engine's network monitor reports a change; nil never wakes
	grantWake chan struct{} // new relay grants landed: sweep now without lifting a refusal fence; nil never wakes
	control   *regionalControl
	mu        sync.Mutex
	engine    relayEngine
	peerID    string
	peerAt    time.Time // when peerID was last bound or prepared (protected by mu)
	cancel    context.CancelFunc
	done      chan struct{}
	ready     chan struct{}
	readyOnce sync.Once
	// provisioning is set while a background provisional preparation for a direct peer runs.
	repair       atomic.Bool // a carrier lost its path; cleared after a successful preparation
	provisioning atomic.Bool
	inbox        chan regionalInbound
	status       RegionalStatus
	lost         string // the pair's relay while its connection is broken (lostRelay; protected by mu)
	// unusableSince is when RegionalStatus first saw no usable relay (protected by mu).
	unusableSince time.Time
	// Protected by authority.mu; renewal timestamps do not revoke an unchanged pair.
	semanticGeneration uint64
	semanticSelf       NetworkBinding
	semanticPeers      map[NetworkBinding]map[NetworkScope]struct{}
}

// newRegionalRecoveryLocked returns recovery state bound to the current node
// private key. Callers hold both Authority.mu and relay.mu.
func (a *Authority) newRegionalRecoveryLocked() *regionalRecovery {
	return &regionalRecovery{authority: a, wake: make(chan struct{}, 1), grantWake: make(chan struct{}, 1), control: newRegionalControl(a.private, time.Now), done: make(chan struct{}), ready: make(chan struct{}), inbox: make(chan regionalInbound, 64)}
}

func (a *Authority) regionalRecoveryLocked() (*regionalRecovery, bool) {
	r := a.relay.recovery
	configured := a.relay.regionalRecoveryConfigured
	if r == nil && configured {
		r = a.newRegionalRecoveryLocked()
		a.relay.recovery = r
	}
	return r, configured
}

func (a *Authority) relayControl(id tailcfg.DERPRegionID, peer key.NodePublic, packet []byte) bool {
	a.relay.mu.Lock()
	r := a.relay.recovery
	a.relay.mu.Unlock()
	if r == nil || !bytes.HasPrefix(packet, regionalControlMagic) {
		return false
	}
	if len(packet) > 2048 {
		return true
	}
	select {
	case r.inbox <- regionalInbound{id, peer, append([]byte(nil), packet...)}:
	default:
	}
	return true
}

// HasRelay reports whether this engine has any relay to use: a region its client engine started with, a fixed relay node
// or relay recovery.
func (a *Authority) HasRelay() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	_, configured := a.regionalRecoveryLocked()
	return configured || a.relay.node.NodeID != "" || a.clientRelay
}

// PrepareRegional starts a single authority-owned recovery worker. A client
// briefly waits for an acknowledged common route before its bootstrap handshake. A host
// prepares independently so initial discovery does not depend on a working pair.
func (a *Authority) PrepareRegional(ctx context.Context, peerID string) error {
	a.mu.Lock()
	if a.closed || !a.usableLocked() {
		a.mu.Unlock()
		return ErrAuthority
	}
	var engine relayEngine
	if a.server != nil {
		engine = a.server.server
	} else if a.clientEngine != nil {
		engine = a.clientEngine
	}
	if engine == nil {
		a.mu.Unlock()
		return ErrAuthority
	}
	a.relay.mu.Lock()
	r, configuredRecovery := a.regionalRecoveryLocked()
	fixedNode := a.relay.node
	a.relay.mu.Unlock()
	if r == nil && !configuredRecovery {
		regionID := regionalID(fixedNode.NodeID)
		var peer key.NodePublic
		var disco key.DiscoPublic
		if peerID != "" && a.current != nil {
			for _, candidate := range a.current.Peers {
				if candidate.Identity.EndpointID == peerID {
					peer, _ = publicKey(candidate.Identity.WireGuardPublicKey)
					disco, _ = parseDiscoKey(candidate.Identity.DiscoPublicKey)
					break
				}
			}
		}
		a.mu.Unlock()
		if fixedNode.NodeID == "" {
			return nil
		}
		if err := engine.PrepareRelay(ctx, regionID); err != nil {
			return err
		}
		if peerID == "" {
			return nil
		}
		server, ok := engine.(*mesh.Server)
		if !ok || peer.IsZero() || disco.IsZero() {
			return ErrRegionalAuthority
		}
		if err := server.EnsureRelayPeer(peer, disco); err != nil {
			return err
		}
		// A reply route, kept apart from the signed home (magicsock derpRoute vs derpAddr); it expires back to the home.
		return engine.SetPeerRelayRegion(peer, regionID)
	}
	if recorder := diagnostics.FromContext(ctx); recorder != nil {
		a.admission.recorder.Store(recorder)
	}
	r.mu.Lock()
	if r.engine == nil {
		r.engine = engine
		r.peerID, r.peerAt = peerID, time.Now()
		lifetime, cancel := context.WithCancel(context.Background())
		r.cancel = cancel
		a.recoveryWorkers.Add(1)
		go func() { defer safego.Report(); defer a.recoveryWorkers.Done(); r.run(lifetime) }()
		if peerID == "" {
			// Establish listening reachability once, concurrently with receive.
			// Magicsock owns reconnects afterwards; this is not an idle probe loop.
			a.recoveryWorkers.Add(1)
			go func() { defer safego.Report(); defer a.recoveryWorkers.Done(); r.prepareListener(lifetime) }()
			a.recoveryWorkers.Add(1)
			go func() { defer safego.Report(); defer a.recoveryWorkers.Done(); r.keepRelays(lifetime) }()
		}
	}
	if peerID != "" {
		r.peerID, r.peerAt = peerID, time.Now()
		r.poke()
	}
	ready := r.ready
	r.mu.Unlock()
	// Direct UDP discovery belongs to magicsock; relay rendezvous must not
	// serialize it. A relay must still carry the traffic while no direct path is
	// proven (magicsock sends via DERP until a disco pong): give the peer a
	// reachable rendezvous in the background, since acknowledged recovery needs
	// the peer to answer and its first relay may be one this machine cannot reach.
	direct := peerID != "" && a.peerHasEndpointsLocked(peerID)
	if direct && r.provisioning.CompareAndSwap(false, true) {
		a.recoveryWorkers.Add(1)
		go func() {
			defer a.recoveryWorkers.Done()
			defer r.provisioning.Store(false)
			background, cancel := context.WithTimeout(context.Background(), regionalProvisionalBound)
			defer cancel()
			go func() {
				select {
				case <-a.done:
					cancel()
				case <-background.Done():
				}
			}()
			_ = r.prepareProvisional(background, peerID)
		}()
	}
	a.mu.Unlock()
	if peerID == "" || direct {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		return ErrRegionalAuthority
	case <-ready:
		return nil
	case <-time.After(regionalAcknowledgedRouteWait):
		return r.prepareProvisional(ctx, peerID)
	}
}

// regionalProvisionalBound bounds one background provisional relay preparation for a direct peer.
const regionalProvisionalBound = 30 * time.Second

// prepareProvisional prevents regional reachability coordination from becoming
// a prerequisite for an otherwise authorized native connection. The signed
// relay grant and exact application peer scope remain the authorization
// boundary; this only chooses a current DERP rendezvous while the recovery
// worker continues looking for an acknowledged common route.
func (r *regionalRecovery) prepareProvisional(ctx context.Context, peerID string) error {
	nodes, peers, _, err := r.snapshot()
	if err != nil {
		return fmt.Errorf("provisional regional snapshot: %w", err)
	}
	if len(nodes) == 0 {
		return fmt.Errorf("%w: no current regional relay grant", ErrRegionalAuthority)
	}
	peer, err := publicKeyForEndpoint(peers, peerID)
	if err != nil {
		return fmt.Errorf("%w: target peer scope is unavailable", ErrRegionalAuthority)
	}
	r.mu.Lock()
	if r.status.Reason == "regional_admission_denied" {
		r.mu.Unlock()
		return fmt.Errorf("%w: regional admission was denied", ErrRegionalAuthority)
	}
	if r.status.NodeID != "" {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	// One relay that refuses authorization or is unreachable must not stop the
	// connection while another granted relay can rendezvous.
	var node RegionalNode
	var prepareErr error
	for _, candidate := range nodes {
		prepareCtx, cancel := context.WithTimeout(ctx, regionalProbeTimeout)
		err := r.engine.PrepareRelay(prepareCtx, regionalID(candidate.NodeID))
		cancel()
		if err == nil {
			node, prepareErr = candidate, nil
			break
		}
		prepareErr = errors.Join(prepareErr, err)
		if ctx.Err() != nil {
			break
		}
	}
	if prepareErr != nil {
		return fmt.Errorf("prepare provisional regional relay: %w", prepareErr)
	}
	// Revalidate after the network operation so expiry, revocation, or a newer
	// acknowledged promotion cannot be overwritten by the provisional route.
	freshNodes, freshPeers, _, err := r.snapshot()
	if err != nil || !sameRegionalNode(freshNodes, node) {
		return fmt.Errorf("%w: regional relay grant changed during preparation", ErrRegionalAuthority)
	}
	freshPeer, err := publicKeyForEndpoint(freshPeers, peerID)
	if err != nil || freshPeer != peer {
		return fmt.Errorf("%w: target peer scope changed during preparation", ErrRegionalAuthority)
	}
	r.mu.Lock()
	denied := r.status.Reason == "regional_admission_denied"
	promoted := r.status.NodeID != ""
	r.mu.Unlock()
	if denied {
		return ErrRegionalAuthority
	}
	if promoted {
		return nil
	}
	server, ok := r.engine.(*mesh.Server)
	if !ok {
		return ErrRegionalAuthority
	}
	disco, err := parseDiscoKey(freshPeers[freshPeer].Identity.DiscoPublicKey)
	if err != nil {
		return err
	}
	if err := server.EnsureRelayPeer(freshPeer, disco); err != nil {
		return err
	}
	// A reply route, kept apart from the signed home (magicsock derpRoute vs derpAddr); it expires back to the home.
	return r.engine.SetPeerRelayRegion(freshPeer, regionalID(node.NodeID))
}

func publicKeyForEndpoint(peers map[key.NodePublic]NetworkPeer, endpointID string) (key.NodePublic, error) {
	for peer, value := range peers {
		if value.Identity.EndpointID == endpointID {
			return peer, nil
		}
	}
	return key.NodePublic{}, ErrRegionalAuthority
}

func sameRegionalNode(nodes []RegionalNode, wanted RegionalNode) bool {
	for _, node := range nodes {
		if node.NodeID == wanted.NodeID && node.NodeGeneration == wanted.NodeGeneration && node.ProcessEpoch == wanted.ProcessEpoch && node.TLSSPKISHA256 == wanted.TLSSPKISHA256 {
			return true
		}
	}
	return false
}
func (a *Authority) RegionalStatus() RegionalStatus {
	a.mu.Lock()
	listener := a.server != nil
	a.mu.Unlock()
	a.relay.mu.Lock()
	r := a.relay.recovery
	a.relay.mu.Unlock()
	if r == nil {
		return RegionalStatus{Redundancy: RedundancyNone}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peerID == "" && !listener {
		// A dialing engine with no pair bound has no relay path to report: pb status warned "No relay is
		// usable" on a machine whose dials all went direct (Linux test machine 2026-10-27). A listener reports its own.
		return RegionalStatus{Redundancy: RedundancyNone}
	}
	// An unusable state is reported once it has lasted regionalWarningDelay (Tailscale's TimeToVisible for
	// its relay warnings, health/warnings.go): a probe round between relays is not a warning.
	if r.status.NodeID == "" && r.status.Reason != "" {
		now := time.Now()
		if r.unusableSince.IsZero() {
			r.unusableSince = now
		}
		if now.Sub(r.unusableSince) < regionalWarningDelay {
			return RegionalStatus{Redundancy: RedundancyNone}
		}
	} else {
		r.unusableSince = time.Time{}
	}
	status := r.status
	status.ProbeFailures = maps.Clone(status.ProbeFailures)
	return status
}

// pair is the peer whose relay path this recovery keeps: the last machine dialed successfully.
func (r *regionalRecovery) pair() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peerID
}

// regionalPairIdle is how long a bound pair is kept after its last dial once no association to it is live. A pair
// that is never released keeps the probe loop sending to every relay every ~3 s forever (an idle machine that dialed
// a peer once: ~5 UDP sends/s and 0.6% of a core, PR-03); Tailscale's endpoint.heartbeat stops after
// sessionActiveTimeout (wgengine/magicsock/endpoint.go) and idle peers leave its active paths.
const regionalPairIdle = 2 * time.Minute

// releaseIdlePair drops the bound pair when it was last used regionalPairIdle ago and no association to it is live
// (Authority.carrierPeers), so the loop parks as it does for a listener with no pair.
func (r *regionalRecovery) releaseIdlePair() {
	r.mu.Lock()
	id, at := r.peerID, r.peerAt
	r.mu.Unlock()
	if id == "" || at.IsZero() || time.Since(at) < regionalPairIdle { // a pair set without a bind time is not aged
		return
	}
	r.authority.mu.Lock()
	live := r.authority.carrierPeers[id] > 0
	r.authority.mu.Unlock()
	if live {
		return
	}
	r.mu.Lock()
	if r.peerID == id {
		r.peerID = ""
	}
	r.mu.Unlock()
}

// BindRegionalPeer moves regional recovery to the pair just dialed successfully. It stayed on the first peer
// ever prepared, so pb status on Linux test machine kept warning "No relay is usable" about a machine no longer in use while
// the pairs that mattered were fine (2026-10-27).
func (a *Authority) BindRegionalPeer(peerID string) {
	a.relay.mu.Lock()
	r := a.relay.recovery
	a.relay.mu.Unlock()
	if r == nil || peerID == "" {
		return
	}
	r.mu.Lock()
	if r.engine != nil {
		r.peerID, r.peerAt = peerID, time.Now()
		r.poke()
	}
	r.mu.Unlock()
}

// relaysMoved makes a running listener with no pair publish and connect a relay set that gained a relay process: it
// parks while idle and would keep advertising only the relays it reached at start (Tailscale re-STUNs and
// reconnects on every DERP map change, wgengine/magicsock/derp.go setDERPMap). A bound pair's sweep already sees it.
func (r *regionalRecovery) relaysMoved() {
	r.mu.Lock()
	listener := r.engine != nil && r.peerID == ""
	r.mu.Unlock()
	if listener && r.repair.CompareAndSwap(false, true) {
		r.poke()
	}
}

// relayDown is whether a listener with relays to use holds no relay connection at all. Its home carrier ends when a
// refused re-admission during an outage latches it (relay/derpquic refused): magicsock's reader stops with it and nothing
// redials it, so a parked listener stayed unreachable inbound until a restart (a Windows runner, 2026-11-12: outbound
// worked, inbound never again). Tailscale's runDerpReader redials the home region for as long as it runs
// (wgengine/magicsock/derp.go). Local state only: no request is made.
func (r *regionalRecovery) relayDown() bool {
	nodes, _, _, err := r.snapshot()
	if err != nil || len(nodes) == 0 {
		return false
	}
	for _, n := range nodes {
		if r.engine.RelayTransport(regionalID(n.NodeID)) != "" {
			return false
		}
	}
	return true
}

// poke wakes demand without treating it as a network change (which lifts refusal fences).
func (r *regionalRecovery) poke() {
	select {
	case r.grantWake <- struct{}{}:
	default:
	}
}

// regionalWarningDelay is how long an unusable relay state lasts before RegionalStatus reports it.
var regionalWarningDelay = 10 * time.Second

func (r *regionalRecovery) stop() {
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
}

func (r *regionalRecovery) snapshot() ([]RegionalNode, map[key.NodePublic]NetworkPeer, uint64, error) {
	a := r.authority
	a.mu.Lock()
	defer a.mu.Unlock()
	// Past the configuration's expiry the last verified one stays in force while Paperboat is unreachable (usableLocked,
	// F21-01); the relays it names stay usable until the candidate set and their grants end.
	if a.current == nil || a.closed {
		return nil, nil, 0, ErrExpiredAuthority
	}
	nodes, _, err := eligible(a.regional, "relay", "derp_quic", nil, a.relayListJudgedAt(serverclock.Now()))
	if err != nil {
		return nil, nil, 0, err
	}
	a.relay.mu.Lock()
	defer a.relay.mu.Unlock()
	var eligible []RegionalNode
	next := make(map[tailcfg.DERPRegionID]RegionalNode)
	for _, n := range nodes {
		g := a.relay.grants[n.NodeID]
		id := regionalID(n.NodeID)
		if old, ok := next[id]; ok && old.NodeID != n.NodeID {
			return nil, nil, 0, ErrRegionalAuthority
		}
		if g.ExpiresAt > serverclock.Now().Unix() && g.NodeGeneration == n.NodeGeneration && g.ProcessEpoch == n.ProcessEpoch {
			// A refresh lands its candidates before its grants. A relay that moved keeps its previous address
			// until its grant from the same refresh arrives: a dial in between would present the replaced
			// grant, which the relay fences for good once another engine of this endpoint showed the new one.
			if prev, ok := a.relay.nodes[id]; ok && prev.NodeID == n.NodeID && g.Generation != a.regional.AuthorizationGeneration && (prev.TLSSPKISHA256 != n.TLSSPKISHA256 || !reflect.DeepEqual(regionForNode(prev), regionForNode(n))) {
				n = prev
			}
			next[id] = n
			eligible = append(eligible, n)
		}
	}
	a.setRelayNodesLocked(next)
	peers := make(map[key.NodePublic]NetworkPeer)
	for _, p := range a.current.Peers {
		active := false
		for _, scope := range p.Scopes {
			if scope.Port == NetworkPort && scopeLive(scope, serverclock.Now().Unix()) {
				active = true
				break
			}
		}
		k, e := publicKey(p.Identity.WireGuardPublicKey)
		if e == nil && active {
			peers[k] = p
		}
	}
	return eligible, peers, r.authorityGeneration(a.current.Self, peers, serverclock.Now().Unix()), nil
}

// relayListJudgedAt is the time the signed relay list is judged at. While renewals fail, a list past its expiry is
// still read as of its last valid second, so the machine can dial its last known relays the moment the network
// returns instead of after the renewal that brings a fresh list: the list only says where the relays are, and each
// relay enforces the grant it is shown (valid up to relaylimits.MaxGrantLifetime), which snapshot still requires
// unexpired against the present. A renewal that lands replaces the list and ends this; a new or changed list is
// verified (signature, expiry) when it arrives, as before. Tailscale keeps using its last DERP map for as long as
// control is unreachable (wgengine/magicsock/derp.go: derpMap is replaced only by SetDERPMap from a new netmap).
// The caller holds a.mu.
func (a *Authority) relayListJudgedAt(now time.Time) time.Time {
	if a.regional != nil && a.regional.ExpiresAt <= now.Unix() && a.renewalFailing.Load() {
		return time.Unix(a.regional.ExpiresAt-1, 0)
	}
	return now
}

func (r *regionalRecovery) receive(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case in := <-r.inbox:
			nodes, peers, generation, err := r.snapshot()
			if err != nil || len(nodes) == 0 {
				// No usable relay grant or configuration (observations are judged as
				// of signing, so idle time alone never lands here): renew now so the
				// peer's next probe (it repeats every 250 ms) is answered; on the refusal backoff, not per probe.
				if r.authority.refusals.due(regionalInboundRefusal, time.Now()) {
					r.authority.RequestRefresh()
				}
				continue
			}
			r.authority.relayAdmitted(regionalInboundRefusal)
			if _, ok := peers[in.peer]; !ok {
				continue
			}
			var node RegionalNode
			for _, n := range nodes {
				if regionalID(n.NodeID) == in.region {
					node = n
					break
				}
			}
			if node.NodeID == "" {
				continue
			}
			reply, _ := r.control.handle(in.peer, node, generation, in.packet, func() error {
				if server, ok := r.engine.(*mesh.Server); ok {
					disco, err := r.authority.peerRelayDisco(node.NodeID, peers[in.peer])
					if err != nil {
						return err
					}
					if err := server.EnsureRelayPeer(in.peer, disco); err != nil {
						return err
					}
				}
				// A reply route, kept apart from the signed home (magicsock derpRoute vs derpAddr); it expires back to the home.
				return r.engine.SetPeerRelayRegion(in.peer, in.region)
			}, r.engine.RelayTransport(in.region))
			if len(reply) > 0 {
				_ = r.engine.SendRelayControl(in.peer, in.region, reply)
			}
		}
	}
}
func (r *regionalRecovery) exchange(ctx context.Context, peer key.NodePublic, node RegionalNode, generation uint64, promote bool, observed *string) error {
	packet, pending, err := r.control.request(peer, node, generation, promote)
	if err != nil {
		return err
	}
	defer r.control.cancel(pending)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	send := func() error { return r.engine.SendRelayControl(peer, regionalID(node.NodeID), packet) }
	if err = send(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case message := <-pending.done:
			if observed != nil {
				*observed = message.Transport
			}
			return nil
		case <-ticker.C:
			if err = send(); err != nil {
				return err
			}
		}
	}
}

type regionalScore struct {
	node          RegionalNode
	rtt           time.Duration
	peerTransport string
	order         int // position in the server's candidate list
}

// regionRTTs maps each region to the best RTT measured to any of its nodes.
func regionRTTs(scores []regionalScore) map[string]time.Duration {
	best := make(map[string]time.Duration, len(scores))
	for _, s := range scores {
		if rtt, ok := best[s.node.Region]; !ok || s.rtt < rtt {
			best[s.node.Region] = s.rtt
		}
	}
	return best
}

// rankRegional orders regions by their best measured RTT, then each region's nodes in the server's order.
// Declared capacity never ranks or refuses a node.
func rankRegional(scores []regionalScore) {
	rtts := regionRTTs(scores)
	sort.Slice(scores, func(i, j int) bool {
		a, b := scores[i], scores[j]
		if ra, rb := rtts[a.node.Region], rtts[b.node.Region]; ra != rb {
			return ra < rb
		}
		if a.node.Region != b.node.Region {
			return a.node.Region < b.node.Region
		}
		if a.order != b.order {
			return a.order < b.order
		}
		return a.node.NodeID < b.node.NodeID
	})
}
func (r *regionalRecovery) run(ctx context.Context) {
	defer close(r.done)
	receiveCtx, cancel := context.WithCancel(ctx)
	receiveDone := make(chan struct{})
	go func() { defer safego.Report(); defer close(receiveDone); r.receive(receiveCtx) }()
	defer func() { cancel(); <-receiveDone }()
	defer r.engine.OnNetworkChange(func() {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	})()
	var selection regionalSelection
	var fence deniedFence
	// Every relay refusing leaves this machine with no relay path at all: recorded once per refused state.
	streak := errorreport.Streak{Operation: "relay", Code: "transport_failed"}
	cursor := 0
	backupID := ""
	retries := make(map[string]regionalRetry)
	refusedAt := make(map[string]uint64) // relays that refused this machine, by the grant generation they refused
	stale := false                       // the last look found no usable relay
	var answered []string                // the relays that answered the last sweep
	var usual answerTime                 // of the selected relay
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.authority.done:
			return
		case <-timer.C:
		case <-r.grantWake:
			// A new grant ends the per-relay retry waits (a refusal is the usual cause); the fence still guards a
			// grant of the same generation, and grants arrive once per refresh, so this cannot spin.
			clear(retries)
		case <-r.wake: // a new network: refused relays get a fresh try now, as Tailscale re-dials DERP on a link change
			fence.networkChanged()
			clear(retries)
			answered, usual = nil, answerTime{} // every carrier is cold on a new network
			r.authority.NetworkChanged()
		}
		// Tailscale's endpoint.heartbeat stops after sessionActiveTimeout
		// (wgengine/magicsock/endpoint.go). With no pair, park before probes
		// and map publications. receive still answers inbound relay control.
		r.releaseIdlePair()
		if r.pair() == "" && !r.repair.Load() {
			if !r.relayDown() {
				// Parked, not stopped: relayDown reads local state only, so a healthy listener still makes no request, no
				// probe and no map publication, but a home carrier that ends while nothing wakes the loop (a latched
				// refusal, a half-dead connection) is found within regionalParkedRecheck and redialed, not at the first
				// relay use after a long idle direct period (cut-16s.md: 16.1 s against the 6.5 s trust window).
				timer.Reset(backoff.Jitter(regionalParkedRecheck))
				continue
			}
			r.repair.Store(true) // the standing relay connection is gone: look again below
		}
		nodes, peers, generation, err := r.snapshot()
		if err != nil || len(nodes) == 0 {
			_ = r.engine.SetRelayRegions(nil)
			r.mu.Lock()
			r.status = RegionalStatus{Redundancy: RedundancyNone, Reason: "no_authorized_common_node"}
			r.mu.Unlock()
			// Stale health observations are the usual cause: renew once, then keep looking at the local
			// state, which costs no request; the authority's own renewal schedule brings later
			// configurations. Asking on every look made every engine fetch its configuration every second
			// for as long as no relay was usable (a relay outage, or relays withheld).
			if !stale {
				stale = true
				r.authority.RequestRefresh()
			}
			timer.Reset(backoff.Jitter(regionalStaleRetry))
			continue
		}
		stale = false
		// A fresh signed grant may recover relay admission even when its pair
		// permissions are unchanged. Keep this fence on issuance generation.
		r.authority.mu.Lock()
		leaseGeneration := uint64(0)
		if r.authority.current != nil {
			leaseGeneration = r.authority.current.Generation
		}
		r.authority.mu.Unlock()
		if fence.holds(leaseGeneration, time.Now()) {
			timer.Reset(regionalProbeDelay())
			continue
		}
		// A stable bounded shortlist is refreshed in the background, not per stream.
		// Retain the selected node while rotating other candidates after failures.
		shortlist := append([]RegionalNode(nil), nodes...)
		if len(shortlist) > regionalShortlist {
			shortlist = nil
			for _, n := range nodes {
				if n.NodeID == selection.current() || n.NodeID == backupID || n.NodeID == selection.candidate {
					shortlist = append(shortlist, n)
				}
			}
			for i := 0; len(shortlist) < regionalShortlist && i < len(nodes); i++ {
				n := nodes[(cursor+i)%len(nodes)]
				present := false
				for _, retained := range shortlist {
					present = present || retained.NodeID == n.NodeID
				}
				if !present {
					shortlist = append(shortlist, n)
				}
			}
		}
		// The engine keeps a carrier's refusal for as long as its region is published: after a newer grant, publish once
		// without it, as the all-refused case below does for every relay.
		open := slices.DeleteFunc(slices.Clone(nodes), func(n RegionalNode) bool {
			at, refused := refusedAt[n.NodeID]
			return refused && at != leaseGeneration
		})
		if len(open) < len(nodes) {
			_ = r.engine.SetRelayRegions(relayRegionsSelectedFirst(open, r.authority.homeFor(open, selection.current())))
			maps.DeleteFunc(refusedAt, func(_ string, at uint64) bool { return at != leaseGeneration })
		}
		if err = r.engine.SetRelayRegions(relayRegionsSelectedFirst(nodes, r.authority.homeFor(nodes, selection.current()))); err != nil {
			timer.Reset(regionalProbeDelay())
			continue
		}
		var peer key.NodePublic
		for k, p := range peers {
			if p.Identity.EndpointID == r.pair() {
				peer = k
				break
			}
		}
		if r.pair() != "" && peer.IsZero() {
			r.mu.Lock()
			r.status = RegionalStatus{Redundancy: RedundancyNone, Reason: "pair_authority_expired"}
			r.mu.Unlock()
			timer.Reset(regionalProbeDelay())
			continue
		}
		cursor = (cursor + regionalShortlist) % len(nodes)
		for id := range retries {
			present := false
			for _, n := range nodes {
				present = present || n.NodeID == id
			}
			if !present {
				delete(retries, id)
			}
		}
		position := make(map[string]int, len(nodes))
		for i, n := range nodes {
			position[n.NodeID] = i
		}
		results := make(chan regionalScore, len(shortlist))
		failures := make(map[string]string)
		var failureMu sync.Mutex
		// A relay that refuses authorization only excludes itself: authority is
		// denied for the generation only when every prepared relay refused.
		var refused, prepared atomic.Int32
		selected := selection.current()
		swept := time.Now()
		sweep, stopSweep := context.WithCancel(ctx)
		fail := func(node, stage string) {
			if sweep.Err() != nil && node != selected && time.Since(swept) < regionalAnswerMax {
				stage = "retry_backoff" // not probed to the end: its retry state stays, and the next sweep probes it again
			}
			failureMu.Lock()
			failures[node] = stage
			failureMu.Unlock()
		}
		// A sweep never waits for a selected relay that is silent: once the others had their time it is over, and the best of
		// those that answered wins like any better relay, with the dwell before the pair moves again. With the connection to
		// the selected relay broken that is when every other relay of the last sweep has answered, otherwise after the time
		// the selected one usually takes. When the selected one did answer, the others get regionalAnswerMax: a relay that died
		// kept the sweep open for its whole timeout, and nobody looked at the selected one meanwhile. Tailscale's netcheck ends
		// its report the same way, once enough regions answered plus a time scaled to their latency (net/netcheck/netcheck.go
		// addNodeLatency, GetReport).
		limit := usual.limit()
		var selectedAnswered atomic.Bool
		var others atomic.Int32 // relays of the last sweep, without the selected one, still to answer
		inLast := func(n RegionalNode) bool { return n.NodeID != selected && slices.Contains(answered, n.NodeID) }
		for _, n := range shortlist {
			if inLast(n) {
				others.Add(1)
			}
		}
		// Two simultaneous preparations bound work while direct discovery continues
		// independently in magicsock. There is no serial four-carrier dial chain.
		slots := make(chan struct{}, 2)
		var workers sync.WaitGroup
		for _, n := range shortlist {
			if retry := retries[n.NodeID]; retry.generation == n.NodeGeneration && retry.epoch == n.ProcessEpoch && time.Now().Before(retry.next) && n.NodeID != selected {
				fail(n.NodeID, "retry_backoff")
				continue
			}
			workers.Add(1)
			go func(n RegionalNode) {
				defer workers.Done()
				if n.NodeID != selected { // the selected relay's time runs from the start: it never queues behind a dead one
					select {
					case slots <- struct{}{}:
					case <-sweep.Done():
						fail(n.NodeID, "retry_backoff")
						return
					}
					defer func() { <-slots }()
				}
				probe, stop := context.WithTimeout(sweep, regionalProbeTimeout)
				defer stop()
				began := time.Now()
				if probeErr := r.engine.PrepareRelay(probe, regionalID(n.NodeID)); probeErr != nil {
					var fatal interface{ Fatal() bool }
					denied := errors.As(probeErr, &fatal) && fatal.Fatal()
					// A draining relay is leaving service, not refusing this grant: leave it at once (refusedAt makes
					// the selected node unreachable, not a possibly lost probe kept for regionalHeardWindow), without the
					// admission-denied fence and grant request. A later successful probe clears it once it serves again.
					if denied || errors.Is(probeErr, derpquic.ErrDraining) {
						if denied {
							refused.Add(1)
						}
						failureMu.Lock()
						refusedAt[n.NodeID] = leaseGeneration
						failureMu.Unlock()
					}
					fail(n.NodeID, "prepare_failed")
					return
				}
				prepared.Add(1)
				r.authority.relayAdmitted(n.NodeID) // it connected and answered under this grant
				failureMu.Lock()
				delete(refusedAt, n.NodeID)
				failureMu.Unlock()
				start := time.Now()
				var peerTransport string
				if !peer.IsZero() {
					if r.exchange(probe, peer, n, generation, false, &peerTransport) != nil {
						fail(n.NodeID, "pair_probe")
						return
					}
				}
				// Windows' clock moves in steps (0.5 to 15.6 ms), so a near relay's answer can take none: a zero is no measurement
				// to validRegionalScores, and one zero dropped the whole sweep.
				results <- regionalScore{node: n, rtt: max(time.Since(start), 1), peerTransport: peerTransport, order: position[n.NodeID]}
				r.foundRelay(n.NodeID)
				if n.NodeID == selected {
					usual.add(time.Since(began))
					selectedAnswered.Store(true)
				} else if inLast(n) && others.Add(-1) == 0 && !peer.IsZero() && r.isLost(selected) {
					stopSweep()
				}
			}(n)
		}
		finished := make(chan struct{})
		go func() { defer safego.Report(); defer close(finished); workers.Wait() }()
		for over, tick := false, time.Tick(limit); !over; {
			select {
			case <-finished:
				over = true
			case <-tick:
				if selected != "" && !peer.IsZero() && len(results) > 0 &&
					(!selectedAnswered.Load() || r.isLost(selected) || time.Since(swept) >= regionalAnswerMax) {
					stopSweep()
				}
			}
		}
		stopSweep()
		close(results)
		var scores []regionalScore
		answered = nil
		for s := range results {
			scores, answered = append(scores, s), append(answered, s.node.NodeID)
		}
		for _, n := range shortlist {
			if stage, failed := failures[n.NodeID]; failed && stage != "retry_backoff" {
				retries[n.NodeID] = retries[n.NodeID].failed(n, time.Now())
			} else if !failed {
				delete(retries, n.NodeID)
			}
		}
		if refused.Load() > 0 && prepared.Load() == 0 {
			if fence.deny(leaseGeneration, time.Now()) { // logged when the state begins, not at every sweep
				diagnosticlog.TryWarn("every relay refused admission; they are tried again with backoff, at once on a network change or a new grant", "generation", leaseGeneration, "failures", fmt.Sprint(failures))
			}
			if ctx.Err() == nil {
				streak.Fail(ctx, "relay_targets", errEveryRelayRefused)
			}
			if ctx.Err() == nil { // a loop dropped mid-sweep must not overwrite its replacement's announcement
				r.authority.admission.denied(leaseGeneration)
			}
			// A refusal answers the grant held: ask for a fresh one on the shared refusal backoff (relay_refusal.go).
			r.authority.relayRefused("")
			_ = r.engine.SetRelayRegions(nil)
			r.mu.Lock()
			r.status = RegionalStatus{Redundancy: RedundancyNone, Reason: "regional_admission_denied", ProbeFailures: failures}
			r.mu.Unlock()
			timer.Reset(regionalProbeDelay())
			continue
		}
		if prepared.Load() > 0 {
			if r.repair.CompareAndSwap(true, false) {
				// STUN ran when the relays did not answer; re-learn the public endpoint now that one does.
				r.engine.ReSTUN("relay-recovered")
			}
			r.authority.relayAdmitted("")
			r.mu.Lock()
			if r.status.Reason == "regional_admission_denied" { // an unbound listener has no scored sweep to replace it
				r.status.Reason, r.status.ProbeFailures = "", nil
			}
			r.mu.Unlock()
			fence.clear()
			streak.Succeed(ctx)
			if ctx.Err() == nil {
				r.authority.admission.restored(leaseGeneration)
			}
		}
		if r.pair() == "" {
			timer.Reset(regionalProbeDelay())
			continue
		}
		if len(scores) == 0 {
			r.mu.Lock()
			r.status = regionalUnscoredStatus(r.status, &selection, time.Now(), "no_mutually_reachable_node", failures)
			r.mu.Unlock()
			timer.Reset(regionalProbeDelay())
			continue
		}

		now := time.Now()
		selection.homeRegion = r.authority.preferredRegion()
		chosen, reason := selection.choose(now, scores)
		if chosen.node.NodeID == "" {
			timer.Reset(regionalProbeDelay())
			continue
		}
		if chosen.node.NodeID != selection.current() {
			// Refreshes advance authority generations independently of long failed
			// preparations. Validate the candidate again and use current authority for
			// the fresh proof rather than carrying the sweep's stale generation.
			fresh, freshPeers, currentGeneration, snapshotErr := r.snapshot()
			valid := false
			for _, n := range fresh {
				if n.NodeID == chosen.node.NodeID && n.NodeGeneration == chosen.node.NodeGeneration && n.ProcessEpoch == chosen.node.ProcessEpoch {
					valid = true
					break
				}
			}
			freshPeer, peerValid := freshPeers[peer]
			if snapshotErr != nil || !valid || freshPeer.Identity.EndpointID != r.pair() || !peerValid {
				timer.Reset(regionalProbeDelay())
				continue
			}
			generation = currentGeneration
			promote, stop := context.WithTimeout(ctx, regionalProbeTimeout)
			// Other concurrent preparations may consume the earlier proof's lease.
			// Reconfirm the selected exact pair immediately before committing it.
			err = r.engine.PrepareRelay(promote, regionalID(chosen.node.NodeID))
			if err == nil {
				err = r.exchange(promote, peer, chosen.node, generation, false, &chosen.peerTransport)
			}
			if err == nil {
				err = r.exchange(promote, peer, chosen.node, generation, true, nil)
			}
			stop()
			if err == nil {
				// A shared authority-mode server does not install an outbound peer
				// until its first meow exchange. Regional selection must precede
				// that exchange, so install the still-authorized signed peer locally
				// before assigning its selected region.
				if server, ok := r.engine.(*mesh.Server); ok {
					disco, discoErr := parseDiscoKey(freshPeer.Identity.DiscoPublicKey)
					if discoErr != nil {
						err = discoErr
					} else {
						err = server.EnsureRelayPeer(peer, disco)
					}
				}
			}
			if err == nil {
				// A reply route, kept apart from the signed home (magicsock derpRoute vs derpAddr); it expires back to the home.
				err = r.engine.SetPeerRelayRegion(peer, regionalID(chosen.node.NodeID))
			}
			if err != nil {
				r.mu.Lock()
				r.status = regionalUnscoredStatus(r.status, &selection, time.Now(), "promotion_not_acknowledged", map[string]string{chosen.node.NodeID: "promotion_failed"})
				r.mu.Unlock()
				timer.Reset(regionalProbeDelay())
				continue
			}
			selection.commit(chosen.node.NodeID, time.Now())
			usual = answerTime{}
		}
		backup, redundancy := regionalBackup(chosen.node, scores)
		backupID = backup
		status := RegionalStatus{NodeID: selection.current(), Region: chosen.node.Region, CombinedRTT: chosen.rtt, BackupNodeID: backup, Redundancy: redundancy, Reason: reason, LocalTransport: r.engine.RelayTransport(regionalID(chosen.node.NodeID)), PeerTransport: chosen.peerTransport}
		r.mu.Lock()
		r.status = status
		r.mu.Unlock()
		r.readyOnce.Do(func() { close(r.ready) })
		timer.Reset(regionalProbeDelay() - time.Since(swept)) // from start to start: a long sweep does not put off the next look
	}
}

// answerTime is how long the selected relay takes to answer, kept as TCP keeps it for its retransmission timer (RFC 6298):
// on a line that loses packets the answers spread, and the limit grows with them.
type answerTime struct{ mean, deviation time.Duration }

func (a *answerTime) add(took time.Duration) {
	took = max(took, 1) // Windows' clock moves in steps
	if a.mean == 0 {
		a.mean, a.deviation = took, took/2
		return
	}
	a.deviation += ((took - a.mean).Abs() - a.deviation) / 4
	a.mean += (took - a.mean) / 8
}

// limit is how long a sweep waits for it; the longest while no answer was measured. Three times the usual leaves room for
// one lost packet to be sent again.
func (a answerTime) limit() time.Duration {
	if a.mean == 0 {
		return regionalAnswerMax
	}
	return min(max(a.mean+4*a.deviation, 3*a.mean, regionalAnswerMin), regionalAnswerMax)
}

// lostRelay notes that the connection to node broke, and is whether that is news about the relay of the bound pair.
func (r *regionalRecovery) lostRelay(node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peerID == "" || r.status.NodeID != node || r.lost == node {
		return false
	}
	r.lost = node
	return true
}

// isLost is whether node's connection broke and it has not answered since.
func (r *regionalRecovery) isLost(node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return node != "" && r.lost == node
}

func (r *regionalRecovery) foundRelay(node string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lost == node {
		r.lost = ""
	}
}

// deniedFence is what a sweep in which every prepared relay refused admission puts on the current grant: the
// relays are not tried again until a newer grant, a network change, or a jittered backoff that doubles from
// 0.5 s to a 5 s cap (Tailscale's DERP client re-dials after every failure the same way, wgengine/magicsock/derp.go
// runDerpReader, and has no fence at all). It is cleared when a relay prepares again.
type deniedFence struct {
	generation uint64
	failures   int
	next       time.Time
	since      time.Time
}

const (
	deniedBackoffBase = 500 * time.Millisecond
	deniedBackoffCap  = 5 * time.Second
)

// holds is whether the relays refused for generation stay unprobed at now.
func (f *deniedFence) holds(lease uint64, now time.Time) bool {
	return f.failures > 0 && lease <= f.generation && now.Before(f.next)
}

// errEveryRelayRefused is a sweep in which every relay refused this machine's admission. It is the relays' answer
// (a refusal, as a 403): recorded once per refused state, but no exception from every machine a relay refuses.
var errEveryRelayRefused error = relaysRefused{}

type relaysRefused struct{}

func (relaysRefused) Error() string         { return "every relay refused admission" }
func (relaysRefused) DiagnosticStatus() int { return 403 }

// deny records a sweep in which every relay refused; it reports whether the refused state just began.
func (f *deniedFence) deny(lease uint64, now time.Time) bool {
	began := f.failures == 0
	if began {
		f.since = now
	}
	f.generation, f.failures = lease, f.failures+1
	f.next = now.Add(backoff.Retry(f.failures, deniedBackoffBase, deniedBackoffCap))
	return began
}

// networkChanged lifts the wait and restarts its backoff; the refused state itself stays until a relay prepares.
func (f *deniedFence) networkChanged() {
	if f.failures > 0 {
		f.failures, f.next = 1, time.Time{}
	}
}

// clear ends the refused state, reporting when it began.
func (f *deniedFence) clear() (time.Time, bool) {
	since, was := f.since, f.failures > 0
	*f = deniedFence{}
	return since, was
}

func regionalProbeDelay() time.Duration {
	var b [1]byte
	if _, err := rand.Read(b[:]); err != nil {
		return regionalProbeInterval
	}
	return 2400*time.Millisecond + time.Duration(b[0])*1200*time.Millisecond/255
}

// Failed nodes back off independently. The sweep timer adds jitter; the cap
// keeps recovery within a signed health lease without fleet-wide retry bursts.
type regionalRetry struct {
	generation uint64
	epoch      string
	attempts   uint8
	next       time.Time
}

func (r regionalRetry) failed(n RegionalNode, now time.Time) regionalRetry {
	if r.generation != n.NodeGeneration || r.epoch != n.ProcessEpoch {
		r = regionalRetry{generation: n.NodeGeneration, epoch: n.ProcessEpoch}
	}
	if r.attempts < 3 {
		r.attempts++
	}
	r.next = now.Add(regionalProbeInterval * time.Duration(1<<(r.attempts-1)))
	return r
}

// authorityGeneration fences changes to authorization, not issuance of a renewed
// signed lease. snapshot still checks current authority, scope and relay expiry.
// The caller holds authority.mu.
func (r *regionalRecovery) authorityGeneration(self NetworkBinding, peers map[key.NodePublic]NetworkPeer, now int64) uint64 {
	projection := make(map[NetworkBinding]map[NetworkScope]struct{}, len(peers))
	for _, peer := range peers {
		scopes := make(map[NetworkScope]struct{})
		for _, scope := range peer.Scopes {
			if !scopeLive(scope, now) {
				continue
			}
			scope.ExpiresAt = 0
			scopes[scope] = struct{}{}
		}
		if len(scopes) != 0 {
			projection[peer.Identity] = scopes
		}
	}
	if r.semanticGeneration == 0 || self != r.semanticSelf || !reflect.DeepEqual(projection, r.semanticPeers) {
		r.semanticGeneration++
		r.semanticSelf = self
		r.semanticPeers = projection
	}
	return r.semanticGeneration
}

// relayRegionsSelectedFirst lists the relay regions with the selected node's first: the engine
// advertises its first region as home, and the nodes come sorted by region name, so the advertised
// home was not the selected relay (peers then meowed to a relay this machine had not chosen).
func relayRegionsSelectedFirst(nodes []RegionalNode, selected string) []*tailcfg.DERPRegion {
	regions := make([]*tailcfg.DERPRegion, 0, len(nodes))
	for _, n := range nodes {
		if n.NodeID == selected {
			regions = append(regions, regionForNode(n))
		}
	}
	for _, n := range nodes {
		if n.NodeID != selected {
			regions = append(regions, regionForNode(n))
		}
	}
	return regions
}

// peerRelayDisco is the disco key a peer relay binds to peer on node: only with a grant for node, and from the peer's
// signed configuration, because a membership grant names no peers (a lookup in the grant's peer list refused every
// peer once grants carried memberships).
func (a *Authority) peerRelayDisco(nodeID string, peer NetworkPeer) (key.DiscoPublic, error) {
	a.relay.mu.Lock()
	_, granted := a.relay.grants[nodeID]
	a.relay.mu.Unlock()
	disco, _ := parseDiscoKey(peer.Identity.DiscoPublicKey)
	if !granted || disco.IsZero() {
		return key.DiscoPublic{}, ErrAuthority
	}
	return disco, nil
}

// regionalUnscoredStatus is the status after a sweep that proved no replacement. Like Tailscale's sticky home
// DERP, the selected relay stays reported while regionalSelection still holds it (heard within
// regionalHeardWindow): one CPU-starved sweep that scores nothing must not report "no relay" for a carrier
// that is still in use. Traffic is unaffected either way; only authority facts (expired, withdrawn or
// refused) clear the selection.
func regionalUnscoredStatus(prev RegionalStatus, selection *regionalSelection, now time.Time, reason string, failures map[string]string) RegionalStatus {
	if held := selection.current(); held != "" && prev.NodeID == held && now.Sub(selection.lastSeen) < regionalHeardWindow {
		prev.Reason, prev.ProbeFailures = reason, failures
		return prev
	}
	return RegionalStatus{Redundancy: RedundancyNone, Reason: reason, ProbeFailures: failures}
}
