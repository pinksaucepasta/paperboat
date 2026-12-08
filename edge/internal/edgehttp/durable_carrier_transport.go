package edgehttp

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	defaultDataCarrierRouteOpenTimeout = 10 * time.Second
	maximumDataCarrierProbeHeader      = 64 << 10
)

type originProbeStatusError struct{ status int }

func (e originProbeStatusError) Error() string         { return "origin readiness request failed" }
func (e originProbeStatusError) DiagnosticStatus() int { return e.status }

var (
	ErrDataCarrierRouteInvalid     = errors.New("invalid durable data-carrier route")
	ErrDataCarrierRouteUnavailable = errors.New("durable data-carrier route is unavailable")
	ErrDataCarrierRouteTransport   = errors.New("durable data-carrier route transport failed")
)

// DataCarrierRouteRegistry owns the edge's authenticated connector sessions.
// A single connector carrier may serve many route assignments; assignments
// select it by the complete connector/session/process/config identity tuple.
// It never stores or accepts a host-local origin address.
type DataCarrierRouteRegistry struct {
	addressAllowed   func(host, address string) bool
	ingressAuthority func(context.Context, route.RouteRule) (connectorprotocol.IngressDecision, error)
	ingressLimits    *IngressLimits
	usage            IngressUsage
	publicTCPIdle    time.Duration
	done             chan struct{}
	once             sync.Once
	mu               sync.RWMutex
	closed           bool
	// byKey holds every attached carrier, keyed by its identity plus an attach serial: a machine keeps a
	// primary and a standby carrier of one identity on each edge (cloudflared's HA connections), so a
	// carrier that dies leaves a live sibling serving new requests at once instead of a re-attach wait.
	byKey map[string]*dataCarrierRouteEntry
	// replicas indexes byKey by identity key, oldest first, at most maximumCarrierReplicas each.
	replicas  map[string][]*dataCarrierRouteEntry
	serial    uint64
	connected chan struct{}
	// lost records tunnels whose carrier just ended, so a request holds for the re-attach.
	lost lostCarriers
}

func tunnelLossKey(accountID, tunnelID string) string { return accountID + "/" + tunnelID }

// maximumCarrierReplicas bounds the carriers one identity keeps on an edge: the machine's primary and
// standby plus one reconnect each that overlaps a not-yet-detected dead predecessor. Attaching past it
// evicts the oldest, as a same-identity attach replaced its predecessor before standby carriers.
const maximumCarrierReplicas = 4

type dataCarrierRouteEntry struct {
	key                       string
	identity                  datacarrier.Identity
	machineIdentityPublicKey  string
	machineIdentityThumbprint string
	server                    *datacarrier.Server
	done                      chan struct{}
	once                      sync.Once
	state                     ReplicaState
}

// ReplicaState is the edge-local, secret-free selection observation for one
// authenticated connector session. RouteIDs is the exact admission set for
// this carrier. Updates replace the complete observation atomically.
type ReplicaState struct {
	Ready         bool
	Generation    uint64
	RouteIDs      []string
	HealthyRoutes []string
	RouteBindings []ReplicaRouteBinding
	FailureDomain string
	Latency       time.Duration
	Capacity      uint32
	// Engine marks an agent's runtime carrier serving its tunnel routes (PLAN 3a step 4). Like a
	// public endpoint (preview) stream, a public tunnel stream on it carries no ingress decision
	// preface: the agent has no connector bootstrap authority to check one against.
	Engine bool
}

// ReplicaRouteBinding retains the immutable server assignment tuple for one
// route on a replica. RouteIDs alone are insufficient because a stale or
// forged route rule can reuse the same route ID across assignment changes.
type ReplicaRouteBinding struct {
	RouteID              string
	AssignmentID         string
	AssignmentGeneration uint64
	RouteGeneration      uint64
	ConfigContentHash    string
}

type DataCarrierRouteRegistryConfig struct {
	IngressAuthority func(context.Context, route.RouteRule) (connectorprotocol.IngressDecision, error)
	IngressLimits    *IngressLimits
	Usage            IngressUsage
	// PublicTCPIdleTimeout closes a public TCP or TLS stream after this long without traffic in
	// either direction; zero keeps idle streams open.
	PublicTCPIdleTimeout time.Duration
	// AddressAllowed, when set, applies the owner's IP allow/deny lists to public TCP and TLS streams.
	AddressAllowed func(host, address string) bool
}

func NewDataCarrierRouteRegistry(config DataCarrierRouteRegistryConfig) (*DataCarrierRouteRegistry, error) {
	if config.PublicTCPIdleTimeout < 0 {
		return nil, ErrDataCarrierRouteInvalid
	}
	limits, err := newIngressLimits(config.IngressLimits)
	if err != nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	return &DataCarrierRouteRegistry{ingressAuthority: config.IngressAuthority, ingressLimits: limits, usage: config.Usage, publicTCPIdle: config.PublicTCPIdleTimeout, addressAllowed: config.AddressAllowed, done: make(chan struct{}), byKey: make(map[string]*dataCarrierRouteEntry), replicas: make(map[string][]*dataCarrierRouteEntry), connected: make(chan struct{}, 1)}, nil
}

// Attach registers one already-authenticated server. The Server identity is
// authoritative; caller-supplied route metadata cannot broaden it.
func (r *DataCarrierRouteRegistry) Attach(server *datacarrier.Server) error {
	return r.attach(server, "", "")
}

// AttachBound registers one authenticated server together with the exact
// enrolled machine verifier material that admitted it. Production durable
// routes use this method so a same-identity replacement cannot accidentally
// reuse an older carrier while the new key is being installed.
func (r *DataCarrierRouteRegistry) AttachBound(server *datacarrier.Server, machineIdentityPublicKey, machineIdentityThumbprint string) error {
	if machineIdentityPublicKey == "" || machineIdentityThumbprint == "" {
		return ErrDataCarrierRouteInvalid
	}
	return r.attach(server, machineIdentityPublicKey, machineIdentityThumbprint)
}

// AttachReplica registers a carrier with its exact route compatibility and
// current health. It is the production multi-connector entry point.
func (r *DataCarrierRouteRegistry) AttachReplica(server *datacarrier.Server, machineIdentityPublicKey, machineIdentityThumbprint string, state ReplicaState) error {
	if err := validateReplicaState(server, state); err != nil {
		return err
	}
	return r.attachState(server, machineIdentityPublicKey, machineIdentityThumbprint, state)
}

func (r *DataCarrierRouteRegistry) attach(server *datacarrier.Server, machineIdentityPublicKey, machineIdentityThumbprint string) error {
	state := ReplicaState{}
	if server != nil {
		state.Generation = server.Identity().Generation
	}
	return r.attachState(server, machineIdentityPublicKey, machineIdentityThumbprint, state)
}

func (r *DataCarrierRouteRegistry) attachState(server *datacarrier.Server, machineIdentityPublicKey, machineIdentityThumbprint string, state ReplicaState) error {
	if r == nil || server == nil {
		return ErrDataCarrierRouteInvalid
	}
	identity := server.Identity()
	if err := identity.Validate(); err != nil {
		return ErrDataCarrierRouteInvalid
	}
	entry := &dataCarrierRouteEntry{identity: identity, machineIdentityPublicKey: machineIdentityPublicKey, machineIdentityThumbprint: machineIdentityThumbprint, server: server, done: make(chan struct{}), state: normalizeReplicaState(state)}
	identityKey := carrierRouteIdentityKey(identity)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrDataCarrierRouteUnavailable
	}
	if old := r.replicaFor(server); old != nil {
		if old.machineIdentityPublicKey != "" && (old.machineIdentityPublicKey != machineIdentityPublicKey || old.machineIdentityThumbprint != machineIdentityThumbprint) {
			r.mu.Unlock()
			return ErrDataCarrierRouteUnavailable
		}
		old.machineIdentityPublicKey = machineIdentityPublicKey
		old.machineIdentityThumbprint = machineIdentityThumbprint
		r.mu.Unlock()
		return nil
	}
	siblings := r.replicas[identityKey]
	for len(siblings) >= maximumCarrierReplicas {
		oldest := siblings[0]
		siblings = siblings[1:]
		delete(r.byKey, oldest.key)
		oldest.once.Do(func() { close(oldest.done) })
	}
	r.serial++
	key := identityKey + "\x00" + fmt.Sprint(r.serial)
	entry.key = key
	r.byKey[key] = entry
	r.replicas[identityKey] = append(siblings, entry)
	r.mu.Unlock()
	select {
	case r.connected <- struct{}{}:
	default: // a wake is already pending; one reconcile covers every carrier connected so far
	}
	go r.watch(entry, key)
	return nil
}

// Connected wakes the route worker when a carrier session attaches, so a route
// pending on that carrier is published now instead of at the next control tick.
// Wakes coalesce into one pending signal; the route worker is its only reader.
func (r *DataCarrierRouteRegistry) Connected() <-chan struct{} { return r.connected }

// UpdateReplicaState applies an observation only to the exact live session.
// A delayed observation from an overlapping old session cannot mutate its
// replacement, even when both share connector and host identity.
func (r *DataCarrierRouteRegistry) UpdateReplicaState(server *datacarrier.Server, state ReplicaState) error {
	if err := validateReplicaState(server, state); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.replicaFor(server)
	if entry == nil {
		return ErrDataCarrierRouteUnavailable
	}
	entry.state = normalizeReplicaState(state)
	return nil
}

func (r *DataCarrierRouteRegistry) recordOpenLatency(entry *dataCarrierRouteEntry, sample time.Duration) {
	if r == nil || entry == nil || sample <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.byKey[entry.key]
	if current != entry || len(entry.state.RouteIDs) == 0 {
		return
	}
	if entry.state.Latency <= 0 {
		entry.state.Latency = sample
	} else {
		// Bounded EWMA smooths transient setup jitter without making a dead
		// carrier sticky; readiness and stream failures remain hard gates.
		entry.state.Latency = (entry.state.Latency*7 + sample) / 8
	}
}

func validateReplicaState(server *datacarrier.Server, state ReplicaState) error {
	if server == nil || state.Generation == 0 || state.Generation != server.Identity().Generation || state.FailureDomain == "" || state.Latency < 0 || state.Capacity == 0 {
		return ErrDataCarrierRouteInvalid
	}
	if len(state.RouteIDs) == 0 || len(state.HealthyRoutes) > len(state.RouteIDs) || len(state.RouteBindings) != len(state.RouteIDs) {
		return ErrDataCarrierRouteInvalid
	}
	seen := make(map[string]bool, len(state.RouteIDs))
	for _, id := range state.RouteIDs {
		if connectorprotocol.ValidateIdentifier(id) != nil || seen[id] {
			return ErrDataCarrierRouteInvalid
		}
		seen[id] = true
	}
	for _, id := range state.HealthyRoutes {
		if !seen[id] {
			return ErrDataCarrierRouteInvalid
		}
	}
	bindingSeen := make(map[string]bool, len(state.RouteBindings))
	for _, binding := range state.RouteBindings {
		if !seen[binding.RouteID] || bindingSeen[binding.RouteID] || connectorprotocol.ValidateIdentifier(binding.AssignmentID) != nil || binding.AssignmentGeneration == 0 || binding.RouteGeneration == 0 || !validRouteContentHash(binding.ConfigContentHash) {
			return ErrDataCarrierRouteInvalid
		}
		bindingSeen[binding.RouteID] = true
	}
	return nil
}

// writesIngressDecision reports whether a stream opened on entry starts with the decision preface.
func writesIngressDecision(entry *dataCarrierRouteEntry, decision *connectorprotocol.IngressDecision) bool {
	return decision != nil && !(entry.state.Engine && decision.Binding.Audience == "public")
}

func normalizeReplicaState(state ReplicaState) ReplicaState {
	state.RouteIDs = append([]string(nil), state.RouteIDs...)
	state.HealthyRoutes = append([]string(nil), state.HealthyRoutes...)
	state.RouteBindings = append([]ReplicaRouteBinding(nil), state.RouteBindings...)
	sort.Strings(state.RouteIDs)
	sort.Strings(state.HealthyRoutes)
	sort.Slice(state.RouteBindings, func(i, j int) bool { return state.RouteBindings[i].RouteID < state.RouteBindings[j].RouteID })
	return state
}

func validRouteContentHash(value string) bool {
	if len(value) != len("sha256:")+64 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if character < '0' || character > '9' && character < 'a' || character > 'f' {
			return false
		}
	}
	return true
}

func (r *DataCarrierRouteRegistry) watch(entry *dataCarrierRouteEntry, key string) {
	defer safego.Report()
	if entry == nil || entry.server == nil {
		return
	}
	select {
	case <-entry.server.Done():
		r.detach(entry, key)
	case <-entry.done:
	case <-r.done:
	}
}

func (r *DataCarrierRouteRegistry) detach(entry *dataCarrierRouteEntry, key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current := r.byKey[key]; current == entry {
		r.remove(entry)
		if !r.siblingLive(entry) {
			r.lost.mark(tunnelLossKey(entry.identity.AccountID, entry.identity.TunnelID))
		}
	}
}

// remove deletes entry from both indexes and ends its watch; the caller holds r.mu.
func (r *DataCarrierRouteRegistry) remove(entry *dataCarrierRouteEntry) {
	delete(r.byKey, entry.key)
	identityKey := carrierRouteIdentityKey(entry.identity)
	siblings := r.replicas[identityKey]
	for index, sibling := range siblings {
		if sibling == entry {
			siblings = append(siblings[:index:index], siblings[index+1:]...)
			break
		}
	}
	if len(siblings) == 0 {
		delete(r.replicas, identityKey)
	} else {
		r.replicas[identityKey] = siblings
	}
	entry.once.Do(func() { close(entry.done) })
}

// replicaFor returns the entry server is attached as; the caller holds r.mu.
func (r *DataCarrierRouteRegistry) replicaFor(server *datacarrier.Server) *dataCarrierRouteEntry {
	for _, entry := range r.replicas[carrierRouteIdentityKey(server.Identity())] {
		if entry.server == server {
			return entry
		}
	}
	return nil
}

// siblingLive reports whether another carrier of entry's tunnel is still attached, so its loss needs no
// re-attach hold: new requests go to that sibling at once. The caller holds r.mu.
func (r *DataCarrierRouteRegistry) siblingLive(entry *dataCarrierRouteEntry) bool {
	for _, sibling := range r.byKey {
		if sibling != entry && sibling.identity.AccountID == entry.identity.AccountID && sibling.identity.TunnelID == entry.identity.TunnelID && !serverDone(sibling.server) {
			return true
		}
	}
	return false
}

// exactEntry returns the best carrier attached under identity: a live, not draining one first, then
// the least loaded, then the newest. The caller holds r.mu.
func (r *DataCarrierRouteRegistry) exactEntry(identity datacarrier.Identity) *dataCarrierRouteEntry {
	var best *dataCarrierRouteEntry
	bestRank, bestLoad := -1, 0
	for _, entry := range r.replicas[carrierRouteIdentityKey(identity)] {
		rank, load := 0, 0
		if entry.server != nil && !serverDone(entry.server) {
			rank, load = 1, entry.server.ActiveStreams()
			if !entry.server.DrainingNow() {
				rank = 2
			}
		}
		if rank > bestRank || rank == bestRank && load <= bestLoad {
			best, bestRank, bestLoad = entry, rank, load
		}
	}
	return best
}

// Detach is pointer-fenced so a closed/replaced carrier cannot remove a new
// session that happens to share a connector identity prefix.
func (r *DataCarrierRouteRegistry) Detach(server *datacarrier.Server) error {
	if r == nil || server == nil {
		return ErrDataCarrierRouteInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.replicaFor(server)
	if entry == nil {
		return nil
	}
	r.remove(entry)
	if serverDone(server) && !r.siblingLive(entry) {
		r.lost.mark(tunnelLossKey(entry.identity.AccountID, entry.identity.TunnelID))
	}
	return nil
}

// Handle owns only the registry registration. CarrierAssembly remains the
// owner that closes the server after this wait returns.
func (r *DataCarrierRouteRegistry) Handle(ctx context.Context, server *datacarrier.Server) error {
	if ctx == nil || server == nil {
		return ErrDataCarrierRouteInvalid
	}
	if err := r.Attach(server); err != nil {
		return err
	}
	defer func() { _ = r.Detach(server) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-server.Done():
		return nil
	case <-r.done:
		return ErrDataCarrierRouteUnavailable
	}
}

func (r *DataCarrierRouteRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		for _, entry := range r.byKey {
			r.remove(entry)
		}
		r.mu.Unlock()
		close(r.done)
	})
	return nil
}

func (r *DataCarrierRouteRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.byKey)
}

// EngineReplicas counts the attached carriers that serve their tunnel routes as an agent's runtime carrier.
func (r *DataCarrierRouteRegistry) EngineReplicas() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	count := 0
	for _, entry := range r.byKey {
		if entry.state.Engine {
			count++
		}
	}
	return count
}

func carrierRouteIdentityKey(identity datacarrier.Identity) string {
	return strings.Join([]string{identity.AccountID, identity.HostID, identity.TunnelID, identity.ConnectorID, identity.SessionID, fmt.Sprint(identity.ProcessGeneration), fmt.Sprint(identity.Generation)}, "\x00")
}

func (r *DataCarrierRouteRegistry) entryFor(rule route.RouteRule, requestID string) (*dataCarrierRouteEntry, error) {
	entries, err := r.entriesFor(rule, requestID)
	if err != nil {
		return nil, err
	}
	return entries[0], nil
}

// entriesFor lists the route's eligible carriers best first; a draining carrier (its host sent
// goaway, e.g. the worker a handover replaced) sorts after every live one.
func (r *DataCarrierRouteRegistry) entriesFor(rule route.RouteRule, requestID string) ([]*dataCarrierRouteEntry, error) {
	if r == nil || rule.Kind != route.TunnelHTTPSWSS && rule.Kind != route.TunnelTCP && rule.Kind != route.TunnelTLS && rule.Kind != route.TunnelPrivateTCP || rule.AccountID == "" || rule.HostID == "" || rule.TunnelID == "" || rule.ConnectorID == "" || rule.ConnectorSessionID == "" || rule.ConnectorProcessGeneration == 0 || rule.ConfigGeneration == 0 {
		return nil, ErrDataCarrierRouteInvalid
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var eligible []*dataCarrierRouteEntry
	for _, entry := range r.byKey {
		// A closed carrier awaiting its detach is never picked: its live standby serves at once.
		if !carrierForRoute(entry, rule) || serverDone(entry.server) {
			continue
		}
		// Legacy exact assignments remain usable until their admission metadata
		// is refreshed into replica state.
		if len(entry.state.RouteIDs) == 0 {
			if entry.identity.HostID == rule.HostID && entry.identity.ConnectorID == rule.ConnectorID && entry.identity.SessionID == rule.ConnectorSessionID && entry.identity.ProcessGeneration == rule.ConnectorProcessGeneration && entry.identity.Generation == rule.ConfigGeneration && (rule.MachineIdentityPublicKey == "" || entry.machineIdentityPublicKey == rule.MachineIdentityPublicKey && entry.machineIdentityThumbprint == rule.MachineIdentityThumbprint) {
				eligible = append(eligible, entry)
			}
			continue
		}
		if !readyRouteReplica(entry, rule) || uint32(entry.server.ActiveStreams()) >= entry.state.Capacity {
			continue
		}
		eligible = append(eligible, entry)
	}
	if len(eligible) == 0 {
		return nil, ErrDataCarrierRouteUnavailable
	}
	draining := make(map[*dataCarrierRouteEntry]bool, len(eligible))
	for _, entry := range eligible {
		draining[entry] = entry.server.DrainingNow()
	}
	sort.Slice(eligible, func(i, j int) bool {
		if draining[eligible[i]] != draining[eligible[j]] {
			return !draining[eligible[i]]
		}
		return replicaLess(eligible[i], eligible[j], requestID)
	})
	return eligible, nil
}

// entryForExactAssignment resolves a private-access request to the one
// connector assignment authorized by its signed grant. Public routing may
// select among healthy replicas, but private TCP must not switch to a sibling
// assignment after authorization.
func (r *DataCarrierRouteRegistry) entryForExactAssignment(rule route.RouteRule) (*dataCarrierRouteEntry, error) {
	if r == nil || rule.AccountID == "" || rule.HostID == "" || rule.TunnelID == "" || rule.ConnectorID == "" || rule.ConnectorSessionID == "" || rule.ConnectorProcessGeneration == 0 || rule.ConfigGeneration == 0 {
		return nil, ErrDataCarrierRouteInvalid
	}
	identity := datacarrier.Identity{AccountID: rule.AccountID, HostID: rule.HostID, TunnelID: rule.TunnelID, ConnectorID: rule.ConnectorID, SessionID: rule.ConnectorSessionID, ProcessGeneration: rule.ConnectorProcessGeneration, Generation: rule.ConfigGeneration}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry := r.exactEntry(identity)
	if entry == nil {
		return nil, fmt.Errorf("%w: exact carrier missing for %s (host %s session %s)", ErrDataCarrierRouteUnavailable, rule.RouteID, rule.HostID, rule.ConnectorSessionID)
	}
	if entry.identity != identity || entry.server == nil || !entry.state.Ready || entry.state.Generation != rule.ConfigGeneration || uint32(entry.server.ActiveStreams()) >= entry.state.Capacity {
		return nil, fmt.Errorf("%w: exact carrier is not ready", ErrDataCarrierRouteUnavailable)
	}
	select {
	case <-entry.server.Done():
		return nil, ErrDataCarrierRouteUnavailable
	default:
	}
	routeID := carrierRouteID(rule)
	binding, ok := replicaRouteBinding(entry.state.RouteBindings, routeID)
	if !ok || !sortedContains(entry.state.HealthyRoutes, routeID) || binding.AssignmentID != rule.AssignmentID || binding.AssignmentGeneration != rule.AssignmentGeneration || binding.RouteGeneration != rule.RouteGeneration || binding.ConfigContentHash != rule.ConfigContentHash {
		return nil, fmt.Errorf("%w: exact route binding mismatch for %s (bound=%t healthy=%t assignment=%t/%t route_generation=%d/%d hash=%t)", ErrDataCarrierRouteUnavailable,
			routeID, ok, sortedContains(entry.state.HealthyRoutes, routeID), binding.AssignmentID == rule.AssignmentID, binding.AssignmentGeneration == rule.AssignmentGeneration,
			binding.RouteGeneration, rule.RouteGeneration, binding.ConfigContentHash == rule.ConfigContentHash)
	}
	return entry, nil
}

func replicaRouteBinding(bindings []ReplicaRouteBinding, routeID string) (ReplicaRouteBinding, bool) {
	index := sort.Search(len(bindings), func(index int) bool { return bindings[index].RouteID >= routeID })
	if index >= len(bindings) || bindings[index].RouteID != routeID {
		return ReplicaRouteBinding{}, false
	}
	return bindings[index], true
}

func sortedContains(values []string, wanted string) bool {
	index := sort.SearchStrings(values, wanted)
	return index < len(values) && values[index] == wanted
}

func replicaLess(left, right *dataCarrierRouteEntry, requestID string) bool {
	if left.state.Latency != right.state.Latency {
		return left.state.Latency < right.state.Latency
	}
	leftLoad := uint64(left.server.ActiveStreams()) * uint64(right.state.Capacity)
	rightLoad := uint64(right.server.ActiveStreams()) * uint64(left.state.Capacity)
	if leftLoad != rightLoad {
		return leftLoad < rightLoad
	}
	// Rotate equal candidates deterministically across failure domains without
	// ever opening more than one stream for a request.
	leftScore := replicaTieScore(requestID, left.state.FailureDomain)
	rightScore := replicaTieScore(requestID, right.state.FailureDomain)
	if leftScore != rightScore {
		return leftScore > rightScore
	}
	return carrierRouteIdentityKey(left.identity) < carrierRouteIdentityKey(right.identity)
}

func replicaTieScore(requestID, failureDomain string) uint64 {
	digest := sha256.Sum256([]byte(requestID + "\x00" + failureDomain))
	return binary.BigEndian.Uint64(digest[:8])
}

// OpenRouteStream opens the canonical connector-v1 StreamOpen through one
// healthy replica for the immutable route/config tuple. The opaque route
// target is never interpreted locally.
func (r *DataCarrierRouteRegistry) OpenRouteStream(ctx context.Context, rule route.RouteRule, requestID string) (io.ReadWriteCloser, error) {
	if ctx == nil || requestID == "" || connectorprotocol.ValidateIdentifier(requestID) != nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	openContext, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
	defer cancel()
	return r.openWithTimeout(openContext, ctx, rule, requestID)
}

// routeEntries lists the carriers for one request, best first. A browser or native decision names the
// rule's own connector session (IngressDecision.Authorize), so such a request opens only on that session.
func (r *DataCarrierRouteRegistry) routeEntries(ctx context.Context, rule route.RouteRule, requestID string) ([]*dataCarrierRouteEntry, error) {
	if _, native := ctx.Value(privateIngressDecisionKey{}).(connectorprotocol.IngressDecision); native || rule.AccessMode != "public" {
		entry, err := r.entryForExactAssignment(rule)
		if err != nil {
			return nil, err
		}
		return []*dataCarrierRouteEntry{entry}, nil
	}
	return r.entriesFor(rule, requestID)
}

// servedRule is rule as served by entry: the server issues a public decision per carrier session
// (ingressprojection), so a sibling replica is authorized by its own assignment's decision.
func servedRule(rule route.RouteRule, entry *dataCarrierRouteEntry) route.RouteRule {
	binding, ok := replicaRouteBinding(entry.state.RouteBindings, carrierRouteID(rule))
	if !ok {
		return rule
	}
	rule.HostID, rule.ConnectorID, rule.ConnectorSessionID, rule.ConnectorProcessGeneration = entry.identity.HostID, entry.identity.ConnectorID, entry.identity.SessionID, entry.identity.ProcessGeneration
	rule.AssignmentID, rule.AssignmentGeneration = binding.AssignmentID, binding.AssignmentGeneration
	return rule
}

// OpenPrivateTCPStream is the non-HTTP access-only carrier seam. Unlike
// public HTTP replica selection, it resolves the exact connector/session and
// assignment authorized by the private-access grant.
func (r *DataCarrierRouteRegistry) OpenPrivateTCPStream(ctx context.Context, rule route.RouteRule, requestID string) (io.ReadWriteCloser, error) {
	if ctx == nil || requestID == "" || connectorprotocol.ValidateIdentifier(requestID) != nil || rule.Kind != route.TunnelPrivateTCP || rule.AccessMode != "private" || rule.Protocol != "private_tcp" {
		return nil, ErrDataCarrierRouteInvalid
	}
	openContext, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
	defer cancel()
	return r.openExactAssignmentWithTimeout(openContext, ctx, rule, requestID)
}

// ProbeRoutes performs a bounded HTTP request through each staged route. It
// deliberately uses the carrier stream and does not dial OriginAddress.
func (r *DataCarrierRouteRegistry) ProbeRoutes(ctx context.Context, rules []route.RouteRule) error {
	if ctx == nil {
		return ErrDataCarrierRouteInvalid
	}
	if r.ingressAuthority != nil {
		for _, rule := range rules {
			probe, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
			stream, err := r.openExactAssignmentWithTimeout(probe, probe, rule, "request_"+uuid.NewString(), "connector_ready")
			if err == nil {
				var ack [1]byte
				_, err = io.ReadFull(stream, ack[:])
				if err == nil && ack[0] != 1 {
					err = ErrDataCarrierRouteUnavailable
				}
				if closeErr := stream.Close(); !expectedPrivateStreamClose(closeErr) {
					err = errors.Join(err, closeErr)
				}
			}
			cancel()
			if err != nil {
				return err
			}
		}
		return nil
	}
	ordered := append([]route.RouteRule(nil), rules...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	for _, rule := range ordered {
		probeContext, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
		requestID := "request_" + uuid.NewString()
		stream, err := r.openExactAssignmentWithTimeout(probeContext, probeContext, rule, requestID)
		if err != nil {
			cancel()
			return err
		}
		host := rule.Hostname
		if rule.HostOverride != "" {
			host = rule.HostOverride
		}
		_, writeErr := io.WriteString(stream, "GET / HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n")
		var response *http.Response
		if writeErr == nil {
			var readErr error
			response, readErr = http.ReadResponse(bufio.NewReader(io.LimitReader(stream, maximumDataCarrierProbeHeader)), &http.Request{Method: http.MethodGet})
			writeErr = readErr
			if writeErr == nil && response.StatusCode >= 500 {
				writeErr = originProbeStatusError{status: response.StatusCode}
			}
		}
		// Readiness consumes headers only. Close the carrier before the HTTP
		// body: net/http may otherwise drain an indefinitely stalled origin.
		if closeErr := stream.Close(); !expectedPrivateStreamClose(closeErr) {
			writeErr = errors.Join(writeErr, closeErr)
		}
		if response != nil && response.Body != nil {
			if closeErr := response.Body.Close(); !expectedPrivateStreamClose(closeErr) {
				writeErr = errors.Join(writeErr, closeErr)
			}
		}
		cancel()
		if writeErr != nil {
			return writeErr
		}
	}
	return nil
}

// ProbePrivateRoutes verifies only the authenticated carrier and route
// binding for access-only private TCP assignments. It intentionally does not
// write an HTTP request or inspect the host-local origin address: private TCP
// forwarding is opened later by its authenticated owner and is never exposed
// through the public HTTP matcher.
func (r *DataCarrierRouteRegistry) ProbePrivateRoutes(ctx context.Context, rules []route.RouteRule) error {
	if ctx == nil {
		return ErrDataCarrierRouteInvalid
	}
	ordered := append([]route.RouteRule(nil), rules...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	for _, rule := range ordered {
		if rule.Kind != route.TunnelPrivateTCP || rule.AccessMode != "private" || rule.Protocol != "private_tcp" {
			return ErrDataCarrierRouteInvalid
		}
		probeContext, cancel := context.WithTimeout(ctx, defaultDataCarrierRouteOpenTimeout)
		requestID := "request_" + uuid.NewString()
		stream, err := r.openExactAssignmentWithTimeout(probeContext, probeContext, rule, requestID)
		if err == nil {
			err = stream.Close()
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// routeStreamKind is the stream kind for rule on entry. On an agent's runtime carrier a stream
// admitted by a viewer's browser decision is http_browser: it carries the decision preface the
// agent re-checks with the server, while a public stream carries none (PLAN 3a 4.4).
func routeStreamKind(ctx context.Context, entry *dataCarrierRouteEntry, rule route.RouteRule) string {
	if _, browser := ctx.Value(browserDecisionKey{}).(connectorprotocol.IngressDecision); browser && entry.state.Engine && rule.Protocol == "http" {
		return "http_browser"
	}
	return durableStreamKind(rule.Protocol)
}

func durableStreamKind(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "private_tcp", "tcp", "tls":
		return "tcp_private"
	case "http":
		return "http"
	case "https":
		return "https"
	case "h2c":
		return "h2c"
	case "websocket", "wss":
		return "websocket"
	case "sse":
		return "sse"
	case "grpc":
		return "grpc"
	default:
		return "https"
	}
}

func carrierRouteID(rule route.RouteRule) string {
	if strings.TrimSpace(rule.RouteID) != "" {
		return rule.RouteID
	}
	if strings.TrimSpace(rule.Target) != "" {
		return rule.Target
	}
	return rule.ID
}

// DataCarrierRouteTransport forwards an HTTP request over the selected
// authenticated carrier. The route match is read from Policy's context, so a
// request cannot choose a different connector by editing its Host header.
type DataCarrierRouteTransport struct {
	registry *DataCarrierRouteRegistry
	openWait time.Duration
}

type DataCarrierRouteTransportConfig struct {
	Registry          *DataCarrierRouteRegistry
	StreamOpenTimeout time.Duration
}

func NewDataCarrierRouteTransport(config DataCarrierRouteTransportConfig) (*DataCarrierRouteTransport, error) {
	if config.Registry == nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	if config.StreamOpenTimeout == 0 {
		config.StreamOpenTimeout = defaultDataCarrierRouteOpenTimeout
	}
	if config.StreamOpenTimeout <= 0 || config.StreamOpenTimeout > time.Minute {
		return nil, ErrDataCarrierRouteInvalid
	}
	return &DataCarrierRouteTransport{registry: config.Registry, openWait: config.StreamOpenTimeout}, nil
}

func (t *DataCarrierRouteTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.registry == nil || request == nil || request.URL == nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	match, ok := RouteMatchFromContext(request.Context())
	if !ok || match.Rule.Kind != route.TunnelHTTPSWSS {
		return nil, ErrDataCarrierRouteInvalid
	}
	if (match.Rule.AccessMode == "private" || match.Rule.AccessMode == "team") && !hasBrowserDecision(request.Context(), match) && !hasNativeIngressDecision(request.Context(), match) {
		// Private durable routes require the explicit private-access decision
		// contract. This transport has no proof source, so never downgrade one
		// to public forwarding.
		return nil, ErrDataCarrierRouteInvalid
	}
	requestID := requestIDFor(request)
	openContext, cancel := context.WithTimeout(request.Context(), t.openWait)
	defer cancel()
	stream, err := t.registry.openWithTimeout(openContext, request.Context(), match.Rule, requestID)
	if err != nil {
		return nil, err
	}
	out := request.Clone(request.Context())
	originalBody := out.Body
	var closeRequestOnce sync.Once
	var closeRequestErr error
	closeRequestBody := func() error {
		closeRequestOnce.Do(func() {
			if originalBody != nil {
				closeRequestErr = originalBody.Close()
			}
		})
		return closeRequestErr
	}
	var upload *requestUploadBody
	if originalBody != nil {
		upload = &requestUploadBody{body: originalBody, closeBody: closeRequestBody}
		out.Body = upload
	}
	stopCancel := context.AfterFunc(request.Context(), func() { _ = closeRequestBody(); _ = stream.Close() })
	out.RequestURI = ""
	out.URL.Scheme = ""
	out.URL.Host = ""
	if match.Rule.HostOverride != "" {
		out.Host = match.Rule.HostOverride
	}
	writeDone := make(chan error, 1)
	go func() {
		writeErr := upload.preserve(out.Write(stream))
		if closeErr := closeRequestBody(); closeErr != nil && !expectedPrivateStreamClose(closeErr) {
			writeErr = errors.Join(writeErr, closeErr)
		}
		if writeErr != nil {
			_ = stream.Close()
		}
		writeDone <- writeErr
	}()
	responseReader := bufio.NewReader(&boundedPreviewResponseHeaderReader{reader: stream, maximum: maximumDataCarrierProbeHeader})
	response, err := readFinalHTTPResponse(responseReader, out)
	if err != nil {
		stopCancel()
		closeErr := stream.Close()
		requestCloseErr := closeRequestBody()
		writeErr := <-writeDone
		return nil, errors.Join(ErrDataCarrierRouteTransport, err, request.Context().Err(), closeErr, requestCloseErr, writeErr)
	}
	response.Request = request
	if response.StatusCode == http.StatusSwitchingProtocols {
		response.Body = &dataCarrierRouteUpgradeBody{reader: responseReader, stream: stream, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody}
	} else {
		response.Body = &dataCarrierPreviewResponseBody{body: response.Body, stream: stream, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody}
	}
	return response, nil
}

// dataCarrierRouteUpgradeBody retains the response reader because it may
// already contain application bytes read together with the 101 headers.
// ReverseProxy requires the response body to be an io.ReadWriteCloser before
// it will bridge an upgraded connection.
type dataCarrierRouteUpgradeBody struct {
	reader           io.Reader
	stream           io.ReadWriteCloser
	stopCancel       func() bool
	writeDone        <-chan error
	closeRequestBody func() error
	lifetimeCancel   context.CancelFunc
	once             sync.Once
	err              error
}

func (b *dataCarrierRouteUpgradeBody) Read(payload []byte) (int, error) {
	if b == nil || b.reader == nil {
		return 0, io.EOF
	}
	return b.reader.Read(payload)
}

func (b *dataCarrierRouteUpgradeBody) Write(payload []byte) (int, error) {
	if b == nil || b.stream == nil {
		return 0, net.ErrClosed
	}
	return b.stream.Write(payload)
}

func (b *dataCarrierRouteUpgradeBody) Close() error {
	if b == nil {
		return nil
	}
	b.once.Do(func() {
		stopPreviewStreamLifetime(b.lifetimeCancel)
		if b.stopCancel != nil {
			b.stopCancel()
		}
		if b.closeRequestBody != nil {
			b.err = joinPrivateStreamError(b.err, b.closeRequestBody())
		}
		if b.stream != nil {
			b.err = joinPrivateStreamError(b.err, b.stream.Close())
		}
		if b.writeDone != nil {
			b.err = joinPrivateStreamError(b.err, <-b.writeDone)
		}
	})
	return b.err
}

func (r *DataCarrierRouteRegistry) openWithTimeout(openCtx, lifetimeCtx context.Context, rule route.RouteRule, requestID string) (io.ReadWriteCloser, error) {
	if openCtx == nil || lifetimeCtx == nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	entries, err := r.routeEntries(openCtx, rule, requestID)
	if errors.Is(err, ErrDataCarrierRouteUnavailable) && r.lost.recent(tunnelLossKey(rule.AccountID, rule.TunnelID)) {
		// The tunnel's carrier just ended; hold for the machine's re-attach instead of an instant 503.
		awaitCarrier(openCtx, carrierReattachWait, func() bool {
			entries, err = r.routeEntries(openCtx, rule, requestID)
			return err == nil
		})
	}
	if err != nil {
		return nil, err
	}
	// A carrier whose open fails has sent nothing, so any request retries once on the next replica,
	// as preview does (preview_carrier_failover.go roundTripCandidates).
	for index, entry := range entries[:min(len(entries), 2)] {
		last := index == len(entries)-1 || index == 1
		stream, err := r.openOnEntry(openCtx, lifetimeCtx, entry, rule, requestID, last)
		if err == nil || last || openCtx.Err() != nil || !errors.Is(err, ErrDataCarrierRouteTransport) {
			return stream, err
		}
	}
	return nil, ErrDataCarrierRouteUnavailable
}

// openOnEntry opens one stream on entry. Only the last candidate opens on a draining carrier: a host
// that sent goaway still serves until it closes (datacarrier.Server.OpenLastResortStream).
func (r *DataCarrierRouteRegistry) openOnEntry(openCtx, lifetimeCtx context.Context, entry *dataCarrierRouteEntry, rule route.RouteRule, requestID string, last bool) (io.ReadWriteCloser, error) {
	open := connectorprotocol.StreamOpen{
		Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion,
		AccountID: entry.identity.AccountID, TunnelID: entry.identity.TunnelID, ConnectorID: entry.identity.ConnectorID,
		SessionID: entry.identity.SessionID, ProcessGeneration: entry.identity.ProcessGeneration,
		Generation: entry.identity.Generation, RouteID: carrierRouteID(rule), RequestID: requestID,
		Kind: routeStreamKind(openCtx, entry, rule),
	}
	decision, err := r.ingressDecision(openCtx, servedRule(rule, entry), open)
	if err != nil {
		return nil, err
	}
	var lease *IngressLease
	if decision != nil {
		lease, err = r.AcquireIngress(openCtx, *decision)
		if err != nil {
			return nil, err
		}
		defer func() {
			if lease != nil {
				lease.Release()
			}
		}()
	}
	started := time.Now()
	openStream := entry.server.OpenStreamWithLifetime
	if last {
		openStream = entry.server.OpenLastResortStream
	}
	stream, err := openStream(openCtx, lifetimeCtx, open)
	if err != nil {
		return nil, errors.Join(ErrDataCarrierRouteTransport, err)
	}
	if writesIngressDecision(entry, decision) {
		if err := connectorprotocol.WriteIngressDecision(stream, *decision, time.Now().UTC()); err != nil {
			_ = stream.Close()
			return nil, err
		}
	}
	var application io.ReadWriteCloser = stream
	if lease != nil {
		application = lease.Wrap(lifetimeCtx, stream)
		lease = nil
	}
	r.recordOpenLatency(entry, time.Since(started))
	return application, nil
}

func (r *DataCarrierRouteRegistry) openExactAssignmentWithTimeout(openCtx, lifetimeCtx context.Context, rule route.RouteRule, requestID string, readiness ...string) (io.ReadWriteCloser, error) {
	if openCtx == nil || lifetimeCtx == nil || requestID == "" || connectorprotocol.ValidateIdentifier(requestID) != nil {
		return nil, ErrDataCarrierRouteInvalid
	}
	entry, err := r.entryForExactAssignment(rule)
	if err != nil {
		return nil, err
	}
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: entry.identity.AccountID, TunnelID: entry.identity.TunnelID, ConnectorID: entry.identity.ConnectorID, SessionID: entry.identity.SessionID, ProcessGeneration: entry.identity.ProcessGeneration, Generation: entry.identity.Generation, RouteID: carrierRouteID(rule), RequestID: requestID, Kind: durableStreamKind(rule.Protocol)}
	if len(readiness) == 1 && readiness[0] == "connector_ready" {
		open.Kind = "connector_ready"
	}
	started := time.Now()
	stream, err := entry.server.OpenStreamWithLifetime(openCtx, lifetimeCtx, open)
	if err != nil {
		return nil, errors.Join(ErrDataCarrierRouteTransport, err)
	}
	r.recordOpenLatency(entry, time.Since(started))
	return stream, nil
}

var _ interface {
	ProbeRoutes(context.Context, []route.RouteRule) error
	OpenRouteStream(context.Context, route.RouteRule, string) (io.ReadWriteCloser, error)
} = (*DataCarrierRouteRegistry)(nil)

func hasNativeIngressDecision(ctx context.Context, match route.RouteMatch) bool {
	d, ok := ctx.Value(privateIngressDecisionKey{}).(connectorprotocol.IngressDecision)
	return ok && nativeIngressMatches(d, match.Rule)
}
