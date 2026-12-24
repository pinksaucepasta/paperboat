package edgehttp

import (
	"context"
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// CompositeRouteMatcher combines independent authoritative route owners. A
// request is accepted only when exactly one owner can acquire it; overlap is
// a fail-closed conflict rather than an order-dependent result.
type CompositeRouteMatcher struct {
	matchers []RouteMatcher
}

func NewCompositeRouteMatcher(matchers ...RouteMatcher) *CompositeRouteMatcher {
	filtered := make([]RouteMatcher, 0, len(matchers))
	for _, matcher := range matchers {
		if matcher != nil {
			filtered = append(filtered, matcher)
		}
	}
	return &CompositeRouteMatcher{matchers: filtered}
}

func (m *CompositeRouteMatcher) Match(host, requestPath string) (route.RouteMatch, error) {
	if m == nil {
		return route.RouteMatch{}, route.ErrNoMatch
	}
	var matched route.RouteMatch
	count := 0
	for _, matcher := range m.matchers {
		candidate, err := matcher.Match(host, requestPath)
		if err != nil {
			if errors.Is(err, route.ErrNoMatch) {
				continue
			}
			return route.RouteMatch{}, err
		}
		matched = candidate
		count++
	}
	if count == 0 {
		return route.RouteMatch{}, route.ErrNoMatch
	}
	if count != 1 {
		return route.RouteMatch{}, route.ErrMatchConflict
	}
	return matched, nil
}

func (m *CompositeRouteMatcher) Acquire(ctx context.Context, host, requestPath string) (*route.StreamLease, route.RouteMatch, error) {
	if m == nil {
		return nil, route.RouteMatch{}, route.ErrNoMatch
	}
	var leases []*route.StreamLease
	var matched route.RouteMatch
	for _, matcher := range m.matchers {
		candidateLease, candidate, err := matcher.Acquire(ctx, host, requestPath)
		if err != nil {
			if errors.Is(err, route.ErrNoMatch) {
				continue
			}
			for _, lease := range leases {
				_ = lease.Close()
			}
			return nil, route.RouteMatch{}, err
		}
		leases = append(leases, candidateLease)
		matched = candidate
	}
	if len(leases) == 0 {
		return nil, route.RouteMatch{}, route.ErrNoMatch
	}
	if len(leases) != 1 {
		for _, lease := range leases {
			_ = lease.Close()
		}
		return nil, route.RouteMatch{}, route.ErrMatchConflict
	}
	return leases[0], matched, nil
}

// LeaseCarrierRouteMatcher adapts the machines' runtime route registry to the
// policy's generation-fenced request boundary. It is exact-host only because
// route ownership and expiry are server-issued admission facts.
type LeaseCarrierRouteMatcher struct {
	registry *DataCarrierLeaseRegistry
}

func NewLeaseCarrierRouteMatcher(registry *DataCarrierLeaseRegistry) *LeaseCarrierRouteMatcher {
	return &LeaseCarrierRouteMatcher{registry: registry}
}

func (m *LeaseCarrierRouteMatcher) Match(host, requestPath string) (route.RouteMatch, error) {
	leased, _, ok := m.lookup(host, requestPath)
	if !ok {
		return route.RouteMatch{}, route.ErrNoMatch
	}
	match := leaseRouteMatch(leased)
	match.Path = requestPath
	return match, nil
}

func (m *LeaseCarrierRouteMatcher) Acquire(ctx context.Context, host, requestPath string) (*route.StreamLease, route.RouteMatch, error) {
	leased, entryDone, ok := m.lookup(host, requestPath)
	if !ok {
		return nil, route.RouteMatch{}, route.ErrNoMatch
	}
	if ctx == nil {
		ctx = context.Background()
	}
	streamContext, cancel := context.WithCancelCause(ctx)
	match := leaseRouteMatch(leased)
	match.Path = requestPath
	lease := route.NewStreamLease(streamContext, match)
	go func() {
		select {
		case <-leased.Server.Done():
			cancel(route.ErrStreamLeaseEnded)
		case <-entryDone:
			cancel(route.ErrStreamLeaseEnded)
		case <-streamContext.Done():
		case <-lease.Done():
			cancel(route.ErrStreamLeaseEnded)
		}
	}()
	return lease, match, nil
}

func (m *LeaseCarrierRouteMatcher) lookup(host, requestPath string) (DataCarrierLeaseRoute, <-chan struct{}, bool) {
	if m == nil || m.registry == nil || !validLeaseMatcherPath(requestPath) {
		return DataCarrierLeaseRoute{}, nil, false
	}
	leased, entryDone, ok := m.registry.acquire(host)
	if !ok || leased.Server == nil {
		return DataCarrierLeaseRoute{}, nil, false
	}
	select {
	case <-leased.Server.Done():
		return DataCarrierLeaseRoute{}, nil, false
	default:
		return leased, entryDone, true
	}
}

func leaseRouteMatch(leased DataCarrierLeaseRoute) route.RouteMatch {
	generation := leased.AttachmentGeneration
	rule := route.RouteRule{ID: leased.RouteID, RouteID: leased.RouteID, RouteGeneration: leased.Revision, Revision: leased.Revision, Generation: generation, ResourceKind: "runtime", AccountID: leased.Identity.AccountID, HostID: leased.Identity.HostID, TunnelID: leased.Identity.TunnelID, ConnectorID: leased.Identity.ConnectorID, ConnectorSessionID: leased.Identity.SessionID, ConnectorProcessGeneration: leased.Identity.ProcessGeneration, ConfigGeneration: leased.Identity.Generation, Node: leased.EdgeNodeID, EdgeProcessEpoch: leased.EdgeProcessEpoch, Kind: route.Kind(runtimewire.RouteKind), MatchType: route.MatchExact, Hostname: leased.Hostname, PathPrefix: "/", Protocol: "https", OriginScheme: "http", PreserveHost: true, DesiredState: "active", ObservedState: "ready"}
	return route.RouteMatch{Rule: rule, Host: leased.Hostname, Path: "/", Generation: generation}
}

func validLeaseMatcherPath(requestPath string) bool {
	return requestPath != "" && strings.HasPrefix(requestPath, "/") && !strings.ContainsAny(requestPath, "\r\n\x00?#") && !strings.Contains(requestPath, "//")
}

// Held lists the hostnames the matchers that can say (the carrier-backed tunnel and runtime matchers) serve now.
func (m *CompositeRouteMatcher) Held() []string {
	if m == nil {
		return nil
	}
	var held []string
	for _, matcher := range m.matchers {
		if owner, ok := matcher.(interface{ Held() []string }); ok {
			held = append(held, owner.Held()...)
		}
	}
	return held
}

// Held lists the runtime hostnames whose carrier is attached.
func (m *LeaseCarrierRouteMatcher) Held() []string {
	if m == nil {
		return nil
	}
	return m.registry.HeldHosts()
}

func (m *CompositeRouteMatcher) HasHTTPSHostname(host string) bool {
	if m == nil {
		return false
	}
	for _, matcher := range m.matchers {
		if owner, ok := matcher.(interface{ HasHTTPSHostname(string) bool }); ok && owner.HasHTTPSHostname(host) {
			return true
		}
	}
	return false
}
func (m *LeaseCarrierRouteMatcher) HasHTTPSHostname(host string) bool {
	_, _, ok := m.lookup(host, "/")
	return ok
}

// HasAdmittedHTTPSHostname grants TLS ownership only to a current restricted
// HTTP assignment backed by an eligible authenticated carrier. Public routes
// still require their current public ingress decision.
func (r *DataCarrierRouteRegistry) HasAdmittedHTTPSHostname(host string, assignments *route.Registry) bool {
	if r == nil {
		return false
	}
	rules := assignments.HTTPSRules(host)
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, rule := range rules {
		if rule.Kind != route.TunnelHTTPSWSS || rule.AccessMode != "private" && rule.AccessMode != "team" {
			continue
		}
		for _, entry := range r.byKey {
			if readyRouteReplica(entry, rule) {
				return true
			}
		}
	}
	return false
}

// HeldHosts lists the holder keys of the active HTTPS tunnel rules and TLS-passthrough tunnel rules that have a ready
// replica attached here: what this node serves that the runtime registry does not know. A rule is announced as its hostname,
// or as its one-label wildcard key; other patterns are left out.
func (r *DataCarrierRouteRegistry) HeldHosts(assignments *route.Registry) []string {
	if r == nil || assignments == nil {
		return nil
	}
	_, rules, ok := assignments.CanonicalSnapshot()
	if !ok {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	byRoute := make(map[string][]*dataCarrierRouteEntry)
	for _, entry := range r.byKey {
		for _, id := range entry.state.HealthyRoutes {
			byRoute[id] = append(byRoute[id], entry)
		}
	}
	var hosts []string
	for _, rule := range rules {
		if rule.Kind != route.TunnelHTTPSWSS && rule.Kind != route.TunnelTLS {
			continue
		}
		key, ok := heldKey(rule)
		if !ok {
			continue
		}
		for _, entry := range byRoute[carrierRouteID(rule)] {
			if readyRouteReplica(entry, rule) && !entry.server.Moved() {
				hosts = append(hosts, key)
				break
			}
		}
	}
	return hosts
}

// Moved reports whether the carrier here of host's tunnel only finishes what it serves: its machine moved.
func (r *DataCarrierRouteRegistry) Moved(host string, assignments *route.Registry) bool {
	if r == nil {
		return false
	}
	rules := assignments.HTTPSRules(host)
	r.mu.RLock()
	defer r.mu.RUnlock()
	moved := false
	for _, rule := range rules {
		if entry := r.byKey[carrierRouteIdentityKey(assignedCarrier(rule))]; entry != nil {
			if !entry.server.Moved() {
				return false
			}
			moved = true
		}
	}
	return moved
}

// heldKey is the holder key a rule is announced under: its lower-case hostname, or the wildcard key of a one-label wildcard
// route (WildcardSuffix holds the suffix without "*."). A wildcard suffix that is not a valid name yields no key.
func heldKey(rule route.RouteRule) (string, bool) {
	if rule.MatchType == route.MatchOneLabelWildcard {
		key := nodemesh.WildcardKey(strings.ToLower(rule.WildcardSuffix))
		return key, nodemesh.ValidKey(key) == nil
	}
	if rule.Hostname == "" || strings.ContainsAny(rule.Hostname, "*?") {
		return "", false
	}
	return strings.ToLower(rule.Hostname), true
}
