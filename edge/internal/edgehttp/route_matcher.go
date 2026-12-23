package edgehttp

import (
	"context"
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// CompositeRouteMatcher combines independent authoritative route owners. A
// request is accepted only when exactly one owner can acquire it; overlap is
// a fail-closed conflict rather than an order-dependent result. The one overlap
// that is no conflict is a temporary tunnel made permanent (tunnelOverLease).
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

// lastingOverLeased: a temporary tunnel made permanent keeps serving its name on its lease until its own route serves it
// on every edge, so both hold the name for a while. New requests go to the lasting route as soon as this edge serves it,
// and streams open on the leased one go on. Only two routes of the same account and machine count; second says the
// lasting one is b.
func lastingOverLeased(a, b route.RouteRule) (second, ok bool) {
	if a.AccountID == "" || a.AccountID != b.AccountID || a.HostID == "" || a.HostID != b.HostID ||
		a.Kind != route.TunnelHTTPSWSS || b.Kind != route.TunnelHTTPSWSS {
		return false, false
	}
	return a.Leased, a.Leased != b.Leased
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
		if count == 1 {
			if tunnel, ok := lastingOverLeased(matched.Rule, candidate.Rule); ok {
				if tunnel {
					matched = candidate
				}
				continue
			}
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
		if len(leases) == 1 {
			if tunnel, ok := lastingOverLeased(matched.Rule, candidate.Rule); ok {
				if tunnel {
					leases[0], candidateLease = candidateLease, leases[0]
					matched = candidate
				}
				_ = candidateLease.Close()
				continue
			}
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

// LeaseCarrierRouteMatcher adapts the authenticated tunnel registry to the
// policy's generation-fenced request boundary. It is exact-host only because
// tunnel route ownership and expiry are server-issued admission facts.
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
	if !ok || leased.Server == nil || leased.Kind != runtimewire.TunnelRouteKind && leased.Kind != runtimewire.RouteKind {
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
	if generation == 0 {
		generation = leased.Identity.Generation
	}
	// The edge knows no lease: the server and hostd bind a leased route as generation 1, so grants for it name generation 1.
	const leaseGeneration = 1
	rule := route.RouteRule{ID: leased.RouteID, RouteID: leased.RouteID, RouteGeneration: leased.Revision, Revision: leased.Revision, Generation: generation, AssignmentID: leased.RouteID, AssignmentGeneration: leaseGeneration, ResourceKind: "tunnel", Leased: true, SessionGeneration: leaseGeneration, Environment: leased.TunnelID, AccountID: leased.Identity.AccountID, HostID: leased.Identity.HostID, TunnelID: leased.TunnelID, ConnectorID: leased.Identity.ConnectorID, ConnectorSessionID: leased.Identity.SessionID, ConnectorProcessGeneration: leased.Identity.ProcessGeneration, ConfigGeneration: leased.Identity.Generation, Node: leased.EdgeNodeID, EdgeProcessEpoch: leased.EdgeProcessEpoch, Kind: route.TunnelHTTPSWSS, MatchType: route.MatchExact, Hostname: leased.Hostname, PathPrefix: "/", Target: leased.Endpoint, Protocol: "https", OriginScheme: "http", AccessMode: leased.AccessMode, PreserveHost: true, DesiredState: "active", ObservedState: "ready"}
	if leased.Kind == runtimewire.RouteKind {
		rule.Kind = route.Kind(runtimewire.RouteKind)
		rule.ResourceKind = "runtime"
		rule.Leased, rule.AssignmentID = false, ""
		rule.TunnelID = leased.Identity.TunnelID
		rule.Target = ""
	}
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

// Held lists the tunnel and runtime hostnames whose carrier is attached.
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

// HasAdmittedHTTPSHostname identifies live server-admitted resources whose HTTP
// requests require independent browser grants. Expiry cannot revoke an admitted
// carrier; its owner must withdraw the route.
func (m *LeaseCarrierRouteMatcher) HasAdmittedHTTPSHostname(host string) bool {
	value, _, ok := m.lookup(host, "/")
	return ok && value.AttachmentGeneration != 0 &&
		(value.Kind == runtimewire.RouteKind || value.AccessMode != datacarrier.AccessPublic)
}

// AuthorizePublicHTTPS refreshes only an exact live public tunnel admission.
// The caller must still inspect the full current ingress snapshot for conflicts.
//
// A temporary tunnel's carrier entry is often replaced right after it turns ready (the host attaches the route again), and a
// decision authorized for the replaced entry is no authority for the new one. The current entry is then authorized
// again, up to leaseAuthorityAttempts times: a name whose entry keeps changing is still refused, and nothing is
// admitted on an entry that was not authorized as it stands (F7-08: such a replacement answered a first visit 404).
func (m *LeaseCarrierRouteMatcher) AuthorizePublicHTTPS(ctx context.Context, host string, authorize func(context.Context, DataCarrierLeaseRoute) (connectorprotocol.IngressDecision, error)) error {
	for attempt := 0; attempt < leaseAuthorityAttempts; attempt++ {
		admission, entryDone, ok := m.lookup(host, "/")
		if !ok || admission.Kind != runtimewire.TunnelRouteKind || admission.AccessMode != "public" || authorize == nil {
			logUnserved("tunnel_authority", host, "carrier", ok, "kind", admission.Kind, "access", admission.AccessMode, "attempt", attempt)
			return connectorprotocol.ErrIngressDenied
		}
		if _, err := authorize(ctx, admission); err != nil {
			return err
		}
		select {
		case <-entryDone:
			continue // replaced while it was authorized: authorize the current entry
		default:
		}
		current, currentDone, ok := m.lookup(host, "/")
		if ok && currentDone == entryDone && sameDataCarrierLeaseRoute(admission, current) {
			return nil
		}
	}
	logUnserved("tunnel_authority", host, "replaced", leaseAuthorityAttempts)
	return connectorprotocol.ErrIngressDenied
}

// leaseAuthorityAttempts bounds how often AuthorizePublicHTTPS follows a carrier entry that was replaced while it was
// being authorized.
const leaseAuthorityAttempts = 3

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
// replica attached here: what this node serves that no tunnel registry knows. A rule is announced as its hostname,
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
