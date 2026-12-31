package control

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/relayshare"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// IngressAuthority holds the edge's ingress decisions from the server. One fetch runs at a time
// (single-flight); a stale set is served while Run refreshes it in the background, so accepts never
// wait on the network except to admit a route the edge has not heard of yet. While the control
// plane is unreachable the last good set stays (F21-17, "until revoked" for the edge): public
// decisions are renewed locally, restricted ones lapse at their expiry because they stand for a
// person's grant. A decision ends only with a newer snapshot. Prior art: Teleport's proxy serves
// from its event-fed cache while auth is down (lib/cache); cloudflared keeps its last remote config.
type IngressAuthority struct {
	Client       *HTTPClient
	NodeID       string
	ProcessEpoch string
	// OnThrottled, when set, receives every applied snapshot's throttle list (the edge's byte limiter follows it).
	OnThrottled func([]connectorprotocol.IngressThrottle)
	// ThrottleDemand, when set, is what each throttled workspace asks of this edge, sent with every fetch.
	ThrottleDemand func(time.Time) map[string]relayshare.Demand
	mu             sync.RWMutex // TunnelOffline, asked on every missed request, only reads
	decisions      []connectorprotocol.IngressDecision
	byHost         map[string][]int                             // indexes into decisions by hostname: a request finds its decisions without walking (or copying) all of them
	throttled      map[string]connectorprotocol.IngressThrottle // hostnames whose workspace used its fair-use bandwidth, from the same fetch
	blocked        map[string]bool                              // hostnames taken down by an operator (to whether the takedown is legal), from the same fetch
	ipRules        map[string]addressRule                       // owner IP allow/deny lists per hostname, from the same fetch
	listed         map[string][]string                          // hostname -> public routes whose owner saved a list of people (IngressIPRule.ListedRoutes)
	navGated       map[string]bool                              // public Free hostnames whose browser page loads need sign-in, from the same fetch
	offline        map[string]bool                              // tunnel hostnames whose machine does not serve them, from the same fetch
	unavailable    map[string]bool                              // hostnames the server withheld for its own failure, from the same fetch
	http01         map[string]connectorprotocol.HTTP01Response  // by token, from the same fetch
	entries        []string                                     // the regions this edge listens for, from the same fetch
	fetched        time.Time
	invalidated    bool
	invalidations  uint64 // a fetch started before the latest Invalidate does not clear it
	version        string // of the held set; asked back so an unchanged set comes as fresh times only
	failures       int
	retryAt        time.Time
	lastErr        error
	outOfSync      time.Time // first failed refresh after a good one; zero while in sync
	inflight       chan struct{}
	warm           chan struct{} // closed by the first successful fetch (Warm)
	wake           chan struct{}
	stop           context.CancelFunc
	done           chan struct{}
	lastForced     time.Time // when the last forced fetch was sent, for the global rate limit
}

// forcedFetchGap is the least time between the starts of two forced fetches: one fetch answers every name.
const forcedFetchGap = 500 * time.Millisecond

// ingressRetryMaximum bounds the backoff between failed refreshes.
const ingressRetryMaximum = 30 * time.Second

// Invalidate fences snapshots fetched before a newly acknowledged route
// becomes locally selectable: the next read refreshes first.
func (a *IngressAuthority) Invalidate() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.invalidated = true
	a.invalidations++
	a.mu.Unlock()
}

// OutOfSync reports since when refreshes fail while the edge serves its last good decisions.
func (a *IngressAuthority) OutOfSync() (time.Time, bool) {
	if a == nil {
		return time.Time{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.outOfSync, !a.outOfSync.IsZero()
}

// Warm is closed once the first fetch of the ingress decisions has been applied: until then a route this edge
// simply has not loaded yet would be denied, so a replacement edge process takes traffic only after it.
func (a *IngressAuthority) Warm() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.warm == nil {
		a.warm = make(chan struct{})
	}
	return a.warm
}

func (a *IngressAuthority) markWarmLocked() {
	if a.warm == nil {
		a.warm = make(chan struct{})
	}
	select {
	case <-a.warm:
	default:
		close(a.warm)
	}
}

func (a *IngressAuthority) Snapshot(ctx context.Context) ([]connectorprotocol.IngressDecision, error) {
	if a == nil || a.Client == nil || ctx == nil {
		return nil, ErrControlInvalid
	}
	return a.snapshot(ctx, false)
}

// Entries are the regions of the TCP and UDP tunnels this edge listens for.
func (a *IngressAuthority) Entries() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.entries
}

// SnapshotForHost returns every binding for the hostname in the current authority: its own, or without one its wildcard's.
func (a *IngressAuthority) SnapshotForHost(ctx context.Context, hostname string) ([]connectorprotocol.IngressDecision, error) {
	if a == nil || a.Client == nil || ctx == nil || hostname == "" {
		return nil, ErrControlInvalid
	}
	return a.snapshotFor(ctx, false, hostname)
}

// RefreshForHost is SnapshotForHost after asking the server again, for a route served here whose decision is missing. Calls
// share one fetch per forcedFetchGap.
func (a *IngressAuthority) RefreshForHost(ctx context.Context, hostname string) ([]connectorprotocol.IngressDecision, error) {
	if a == nil || a.Client == nil || ctx == nil || hostname == "" {
		return nil, ErrControlInvalid
	}
	return a.snapshotFor(ctx, true, hostname)
}

// Start runs the background refresh until Shutdown.
func (a *IngressAuthority) Start(ctx context.Context) error {
	if a == nil || a.Client == nil || ctx == nil {
		return ErrControlInvalid
	}
	a.mu.Lock()
	if a.stop != nil {
		a.mu.Unlock()
		return ErrControlInvalid
	}
	if a.wake == nil {
		a.wake = make(chan struct{}, 1)
	}
	runCtx, cancel := context.WithCancel(ctx)
	a.stop, a.done = cancel, make(chan struct{})
	wake, done := a.wake, a.done
	a.mu.Unlock()
	go func() {
		defer safego.Report()
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		_, _ = a.refresh(runCtx, false)
		for {
			a.mu.Lock()
			wait := time.Until(a.retryAt)
			a.mu.Unlock()
			var retry <-chan time.Time
			if wait > 0 {
				retry = time.After(wait) // the end of a backoff, not up to a tick later
			}
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			case <-wake:
			case <-retry:
			}
			a.mu.Lock()
			// Out of sync: retry as soon as the backoff allows (refresh honours retryAt); a forced temporary tunnel miss is
			// refused meanwhile, so waiting for the 5 s age refused new temporary tunnels longer than the failure lasted.
			stale := !a.fetched.IsZero() && time.Since(a.fetched) >= connectorprotocol.IngressRefreshInterval || !a.outOfSync.IsZero()
			a.mu.Unlock()
			_, _ = a.refresh(runCtx, stale)
		}
	}()
	return nil
}

func (a *IngressAuthority) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	stop, done := a.stop, a.done
	a.mu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// snapshot is the accept path. With the background loop running it never fetches while the control
// plane is unhealthy (out of sync or backing off): it serves the last decisions, public ones
// renewed locally past their expiry, restricted ones lapsing, and kicks the loop. Only a healthy
// edge meeting a route it has not heard of (force) or one fenced by Invalidate waits for one
// bounded refresh, so a route just made ready is not refused. Without a loop (tests) it fetches inline.
func (a *IngressAuthority) snapshot(ctx context.Context, force bool) ([]connectorprotocol.IngressDecision, error) {
	return a.snapshotFor(ctx, force, "")
}

// snapshotFor is snapshot for one hostname's decisions (every decision when hostname is empty). A request asks for its own
// name: copying all the decisions (each ~600 bytes) per request was 12% of an edge's CPU at 1,000 routes and grows with them.
func (a *IngressAuthority) snapshotFor(ctx context.Context, force bool, hostname string) ([]connectorprotocol.IngressDecision, error) {
	a.mu.Lock()
	if a.stop == nil {
		a.mu.Unlock()
		decisions, err := a.refresh(ctx, force)
		if hostname == "" || err != nil {
			return decisions, err
		}
		wild, _ := nodemesh.WildcardMatch(hostname)
		var out, covering []connectorprotocol.IngressDecision
		for _, d := range decisions {
			switch d.Binding.Hostname {
			case hostname:
				out = append(out, d)
			case wild:
				covering = append(covering, d)
			}
		}
		if len(out) == 0 {
			out = covering
		}
		return out, nil
	}
	now := time.Now().UTC()
	healthy := a.outOfSync.IsZero() && !now.Before(a.retryAt) && !a.fetched.IsZero()
	if (force || a.invalidated) && healthy {
		a.mu.Unlock()
		return a.refresh(ctx, force)
	}
	stale := a.invalidated || a.fetched.IsZero() || now.Sub(a.fetched) >= connectorprotocol.IngressRefreshInterval
	if stale {
		a.kickLocked()
	}
	defer a.mu.Unlock()
	if a.fetched.IsZero() {
		if a.lastErr != nil {
			return nil, a.lastErr
		}
		return nil, ErrControlUnavailable
	}
	if hostname != "" {
		return a.servedHostLocked(now, hostname), nil
	}
	return a.servedLocked(now), nil
}

// refresh returns the current decisions, fetching first when the set is missing, invalidated,
// forced, or holds an expired decision, unless refreshes are backing off after a failure.
func (a *IngressAuthority) refresh(ctx context.Context, force bool) ([]connectorprotocol.IngressDecision, error) {
	// A caller fenced only by Invalidate whose deadline passes while the fetch runs gets the held set: its routes
	// stay valid, and a TLS handshake dropped instead was a failed request (edge handover 2026-11-12 22:28Z: the
	// replacement activated a route generation, the server answered slowly, a temporary tunnel handshake closed after 2 s).
	// A forced refresh (a route this edge has not heard of) still fails with the deadline.
	fenced := !force
	timedOut := func(err error) ([]connectorprotocol.IngressDecision, error) {
		a.mu.Lock() // servedLocked renews public decisions in place
		defer a.mu.Unlock()
		if !fenced || a.fetched.IsZero() {
			return nil, err
		}
		return a.servedLocked(time.Now().UTC()), nil
	}
	for {
		a.mu.Lock()
		now := time.Now().UTC()
		need := force || a.invalidated || a.fetched.IsZero()
		for _, decision := range a.decisions {
			if !now.Before(decision.ExpiresAt) {
				need = true
				break
			}
		}
		if !need || now.Before(a.retryAt) {
			// Never while backing off: the loop itself refreshes here, so it woke itself without pause and burned a whole
			// core for as long as the control plane failed. The loop asks again at retryAt.
			if !now.Before(a.retryAt) && !a.fetched.IsZero() && now.Sub(a.fetched) >= connectorprotocol.IngressRefreshInterval {
				a.kickLocked()
			}
			defer a.mu.Unlock()
			if a.fetched.IsZero() {
				return nil, a.lastErr
			}
			return a.servedLocked(now), nil
		}
		if a.inflight != nil {
			done := a.inflight
			a.mu.Unlock()
			select {
			case <-done:
				force = false
				continue
			case <-ctx.Done():
				return timedOut(ctx.Err())
			}
		}
		if force {
			if wait := time.Until(a.lastForced.Add(forcedFetchGap)); wait > 0 {
				a.mu.Unlock()
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
					continue
				case <-ctx.Done():
					timer.Stop()
					return timedOut(ctx.Err())
				}
			}
			a.lastForced = time.Now()
		}
		done := make(chan struct{})
		a.inflight = done
		generation := a.invalidations
		a.mu.Unlock()
		// The fetch is shared, so it keeps its own bound, never the starting caller's: a 2 s public TCP reconcile
		// cancelled 2-3 s answers and counted a control failure for every waiter (server deploys 2026-11-12 19:54Z).
		go func() {
			fetch, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectorprotocol.IngressFetchTimeout)
			var demand map[string]relayshare.Demand
			if a.ThrottleDemand != nil {
				demand = a.ThrottleDemand(time.Now())
			}
			snapshot, err := a.Client.IngressDecisions(fetch, a.NodeID, a.ProcessEpoch, a.heldVersion(), demand)
			cancel()
			a.mu.Lock()
			a.recordLocked(time.Now().UTC(), snapshot, err, generation == a.invalidations)
			a.inflight = nil
			close(done)
			a.mu.Unlock()
		}()
		select {
		case <-done:
		case <-ctx.Done():
			return timedOut(ctx.Err())
		}
		a.mu.Lock()
		if a.fetched.IsZero() {
			err := a.lastErr
			a.mu.Unlock()
			return nil, err
		}
		out := a.servedLocked(time.Now().UTC())
		a.mu.Unlock()
		return out, nil
	}
}

func (a *IngressAuthority) recordLocked(now time.Time, snapshot IngressSnapshot, err error, fenced bool) {
	if err != nil {
		a.failures++
		a.lastErr = err
		a.retryAt = now.Add(ingressRetryDelay(a.failures))
		if a.outOfSync.IsZero() && !a.fetched.IsZero() {
			a.outOfSync = now
		}
		return
	}
	if snapshot.Unchanged {
		if err := a.refreshTimesLocked(now, snapshot); err != nil {
			a.version = ""
			a.recordLocked(now, IngressSnapshot{}, err, fenced)
		} else {
			a.markWarmLocked()
			a.fetched = now
			if fenced {
				a.invalidated = false
			}
			a.failures, a.retryAt, a.lastErr, a.outOfSync = 0, time.Time{}, nil, time.Time{}
			a.throttleLocked(snapshot.Throttled)
		}
		return
	}
	a.decisions, a.fetched, a.version = snapshot.Decisions, now, snapshot.Version
	a.entries = snapshot.Entries
	a.indexDecisionsLocked()
	a.markWarmLocked()
	if fenced {
		a.invalidated = false
	}
	a.failures, a.retryAt, a.lastErr, a.outOfSync = 0, time.Time{}, nil, time.Time{}
	a.throttleLocked(snapshot.Throttled)
	a.blocked = make(map[string]bool, len(snapshot.Blocked))
	for _, b := range snapshot.Blocked {
		a.blocked[b.Hostname] = b.Legal
	}
	a.offline = make(map[string]bool, len(snapshot.Offline))
	for _, o := range snapshot.Offline {
		a.offline[o.Hostname] = true
	}
	a.unavailable = make(map[string]bool, len(snapshot.Unavailable))
	for _, u := range snapshot.Unavailable {
		a.unavailable[u.Hostname] = true
	}
	a.ipRules = make(map[string]addressRule, len(snapshot.IPRules))
	a.listed = make(map[string][]string)
	a.navGated = make(map[string]bool)
	for _, r := range snapshot.IPRules {
		a.ipRules[r.Hostname] = compileAddressRule(r)
		if len(r.ListedRoutes) > 0 {
			a.listed[r.Hostname] = r.ListedRoutes
		}
		if r.NavigationGated {
			a.navGated[r.Hostname] = true
		}
	}
	a.http01 = make(map[string]connectorprotocol.HTTP01Response, len(snapshot.HTTP01))
	for _, r := range snapshot.HTTP01 {
		a.http01[r.Token] = r
	}
}

// throttleLocked applies an answer's throttle list: every answer has it, as the speeds follow the traffic.
func (a *IngressAuthority) throttleLocked(throttled []connectorprotocol.IngressThrottle) {
	a.throttled = make(map[string]connectorprotocol.IngressThrottle, len(throttled))
	for _, t := range throttled {
		a.throttled[t.Hostname] = t
	}
	if a.OnThrottled != nil {
		a.OnThrottled(throttled)
	}
}

// heldVersion is the version of the held set, or empty when it must be fetched whole.
func (a *IngressAuthority) heldVersion() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fetched.IsZero() {
		return ""
	}
	return a.version
}

// refreshTimesLocked gives the held decisions the fresh times of an unchanged answer.
func (a *IngressAuthority) refreshTimesLocked(now time.Time, snapshot IngressSnapshot) error {
	if len(snapshot.Expiries) != len(a.decisions) {
		return ErrControlUnavailable
	}
	next := append([]connectorprotocol.IngressDecision(nil), a.decisions...)
	for i := range next {
		next[i].IssuedAt, next[i].ExpiresAt = snapshot.IssuedAt, snapshot.Expiries[i]
		if next[i].Validate(now) != nil {
			return ErrControlUnavailable
		}
	}
	a.decisions = next
	a.indexDecisionsLocked()
	return nil
}

// hostIndexesLocked are the positions of hostname's decisions. Decisions set through refresh are indexed; a set that is not (a
// zero authority holding none, or one built field by field in a test) is searched.
func (a *IngressAuthority) hostIndexesLocked(hostname string) []int {
	if a.byHost != nil || len(a.decisions) == 0 {
		return a.byHost[hostname]
	}
	var out []int
	for i, d := range a.decisions {
		if d.Binding.Hostname == hostname {
			out = append(out, i)
		}
	}
	return out
}

func (a *IngressAuthority) indexDecisionsLocked() {
	a.byHost = make(map[string][]int, len(a.decisions))
	for i, d := range a.decisions {
		a.byHost[d.Binding.Hostname] = append(a.byHost[d.Binding.Hostname], i)
	}
}

// HTTP01KeyAuthorization returns the key authorization the last good snapshot
// holds for an http-01 challenge at host. Responses are never served for a
// different hostname than the one the server issued them for.
func (a *IngressAuthority) HTTP01KeyAuthorization(host, token string) (string, bool) {
	if a == nil {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	response, ok := a.http01[token]
	if !ok || response.Hostname != host {
		return "", false
	}
	return response.KeyAuthorization, true
}

// servedLocked copies the decisions. A public decision near its expiry is renewed locally for one
// authority lifetime when refreshes fail or are overdue (it ends only with a newer snapshot); an
// expired restricted one is left out.
func (a *IngressAuthority) servedLocked(now time.Time) []connectorprotocol.IngressDecision {
	out := make([]connectorprotocol.IngressDecision, 0, len(a.decisions))
	for i := range a.decisions {
		if d, ok := a.servedDecisionLocked(now, i); ok {
			out = append(out, d)
		}
	}
	return out
}

// servedHostLocked is servedLocked for the decisions of one hostname, or without any for those of the wildcard over it.
func (a *IngressAuthority) servedHostLocked(now time.Time, hostname string) []connectorprotocol.IngressDecision {
	indexes := a.hostIndexesLocked(hostname)
	if wild, ok := nodemesh.WildcardMatch(hostname); ok && len(indexes) == 0 {
		indexes = a.hostIndexesLocked(wild)
	}
	var out []connectorprotocol.IngressDecision
	for _, i := range indexes {
		if d, ok := a.servedDecisionLocked(now, i); ok {
			out = append(out, d)
		}
	}
	return out
}

func (a *IngressAuthority) servedDecisionLocked(now time.Time, i int) (connectorprotocol.IngressDecision, bool) {
	d := a.decisions[i]
	overdue := !a.outOfSync.IsZero() || !now.Before(d.ExpiresAt)
	if overdue && now.Add(connectorprotocol.IngressRefreshInterval).After(d.ExpiresAt) {
		if d.Binding.Audience != "public" {
			return d, false
		}
		d.IssuedAt, d.ExpiresAt = now, now.Add(connectorprotocol.IngressAuthorityLifetime)
		a.decisions[i] = d
	}
	return d, true
}

func (a *IngressAuthority) kickLocked() {
	if a.wake == nil {
		return
	}
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// ingressRetryDelay is a full-jitter exponential backoff from 1 s up to ingressRetryMaximum.
func ingressRetryDelay(failures int) time.Duration {
	ceiling := time.Second << min(failures-1, 5)
	if ceiling > ingressRetryMaximum {
		ceiling = ingressRetryMaximum
	}
	return time.Duration(rand.Int64N(int64(ceiling)) + 1)
}

func (a *IngressAuthority) ResolveDecision(ctx context.Context, candidate connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
	decisions, err := a.Snapshot(ctx)
	if err != nil {
		return connectorprotocol.IngressDecision{}, err
	}
	now := time.Now().UTC()
	for _, current := range decisions {
		open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: candidate.Binding.AccountID, TunnelID: candidate.Binding.TunnelID, ConnectorID: candidate.ConnectorID, SessionID: candidate.SessionID, ProcessGeneration: candidate.ProcessGeneration, Generation: candidate.ConfigGeneration, RouteID: candidate.Binding.RouteID, RequestID: "tcp-authority-refresh", Kind: "tcp_public"}
		if candidate.Revalidate(current, open, a.NodeID, a.ProcessEpoch, now) == nil {
			return current, nil
		}
	}
	return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
}

// RouteListed reports whether the last server snapshot marks this public route of hostname as one whose owner saved a
// list of people; an empty routeID asks for any route of the hostname.
func (a *IngressAuthority) RouteListed(hostname, routeID string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	routes := a.listed[hostname]
	return routeID == "" && len(routes) > 0 || slices.Contains(routes, routeID)
}

// NavigationGated reports whether the last server snapshot lists hostname as a public Free publication whose browser
// page loads need a browser sign-in (owner or the listed emails/domain); its other requests pass as public.
func (a *IngressAuthority) NavigationGated(hostname string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.navGated[hostname]
}

// TunnelOffline reports whether the last server snapshot lists hostname as an active tunnel whose machine is offline,
// asleep or stopped serving it: an edge with no holder to forward it to gives it TLS and the "machine offline" page. It
// never stops a forward: a holder whose carrier came back (newer than this snapshot) still serves it.
func (a *IngressAuthority) TunnelOffline(hostname string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	wild, _ := nodemesh.WildcardMatch(hostname)
	return a.offline[hostname] || a.offline[wild]
}

// Withheld reports whether the last server snapshot withheld the hostname: an operator took it down, or the server
// could not issue its decision (ErrServerWithheld). The edge still completes TLS for that name so the request is
// answered with its page (451 or 403 for a takedown, 503 for the server's failure) instead of a close or a 404.
func (a *IngressAuthority) Withheld(hostname string) bool {
	return a.withheldError(hostname) != nil
}

// Unavailable reports whether the last server snapshot withheld the hostname for the server's own failure.
func (a *IngressAuthority) Unavailable(hostname string) bool {
	return errors.Is(a.withheldError(hostname), ErrServerWithheld)
}

// ErrServerWithheld is a route the server withheld for its own failure (its usage accounting, its payer): an
// internal failure, answered 503 with a support reference, never "does not exist".
var ErrServerWithheld = fmt.Errorf("%w: the server could not issue this route's decision", ErrControlUnavailable)

// withheldError is the typed refusal for a hostname withheld by its own name or by the wildcard over it; nil otherwise.
func (a *IngressAuthority) withheldError(hostname string) error {
	if a == nil {
		return nil
	}
	wild, _ := nodemesh.WildcardMatch(hostname)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, name := range []string{hostname, wild} {
		if legal, blocked := a.blocked[name]; blocked {
			return connectorprotocol.PublicationBlockedError{Legal: legal}
		}
	}
	if a.unavailable[hostname] || a.unavailable[wild] {
		return ErrServerWithheld
	}
	return nil
}

func (a *IngressAuthority) Resolve(ctx context.Context, r route.RouteRule) (connectorprotocol.IngressDecision, error) {
	if a == nil || a.Client == nil || ctx == nil {
		return connectorprotocol.IngressDecision{}, ErrControlInvalid
	}
	// A wildcard rule is served under its wildcard's decision; r.Hostname is the name asked for, which an operator may have
	// taken down on its own.
	name := r.Hostname
	if r.WildcardSuffix != "" {
		name = nodemesh.WildcardKey(r.WildcardSuffix)
		if err := a.withheldError(r.Hostname); errors.Is(err, connectorprotocol.ErrPublicationBlocked) {
			return connectorprotocol.IngressDecision{}, err
		}
	}
	decisions, err := a.snapshotFor(ctx, false, name)
	if err != nil {
		return connectorprotocol.IngressDecision{}, err
	}
	id := r.RouteID
	if id == "" {
		id = r.ID
	}
	// A route update bumps only the route generation. The server publishes the new decision at once, the edge activates
	// the new rule a moment later: until then the active rule still names the older generation. Serve it on the newer
	// decision of the same route (same audience, policy, carrier and assignment, so no wider access) instead of a 502.
	for _, newer := range []bool{false, true} {
		for _, d := range decisions {
			generation := d.Binding.RouteGeneration == r.RouteGeneration || newer && d.Binding.RouteGeneration > r.RouteGeneration
			if d.Binding.Hostname == name && d.Binding.RouteID == id && d.Binding.TunnelID == r.TunnelID && d.Binding.AccountID == r.AccountID && d.ConnectorID == r.ConnectorID && d.SessionID == r.ConnectorSessionID && d.ProcessGeneration == r.ConnectorProcessGeneration && d.ConfigGeneration == r.ConfigGeneration && d.AssignmentGeneration == r.AssignmentGeneration && generation && d.Binding.Audience == r.AccessMode && d.PolicyGeneration == r.ViewerPolicyGeneration && d.Validate(time.Now().UTC()) == nil {
				return d, nil
			}
		}
	}
	// The route exists but an operator took it down: say so, never forward.
	if err := a.withheldError(r.Hostname); err != nil {
		return connectorprotocol.IngressDecision{}, err
	}
	return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
}

// addressRule is one hostname's owner IP lists, parsed.
type addressRule struct{ allow, deny []netip.Prefix }

// compileAddressRule parses the lists; an entry that does not parse matches nothing in allow (so an
// allow list never widens) and everything in deny (so a deny list never narrows).
func compileAddressRule(r connectorprotocol.IngressIPRule) addressRule {
	var rule addressRule
	for _, entry := range r.Allow {
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			rule.allow = append(rule.allow, prefix)
		} else if len(rule.allow) == 0 {
			rule.allow = append(rule.allow, netip.Prefix{}) // keeps the list non-empty: nothing is allowed by it
		}
	}
	for _, entry := range r.Deny {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			prefix = netip.MustParsePrefix("::/0")
			rule.deny = append(rule.deny, netip.MustParsePrefix("0.0.0.0/0"))
		}
		rule.deny = append(rule.deny, prefix)
	}
	return rule
}

// AddressAllowed reports whether the owner's IP lists for hostname let address in: no deny entry
// matches it, and an allow entry does when the allow list is not empty. A hostname without lists
// lets every address in; an address that does not parse is refused only when lists exist.
func (a *IngressAuthority) AddressAllowed(hostname, address string) bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	rule, ok := a.ipRules[hostname]
	a.mu.Unlock()
	if !ok {
		return true
	}
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	for _, prefix := range rule.deny {
		if prefix.Contains(addr) {
			return false
		}
	}
	if len(rule.allow) == 0 {
		return true
	}
	for _, prefix := range rule.allow {
		if prefix.IsValid() && prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// SnapshotAge is how long ago the held ingress snapshot was last confirmed; negative when none was fetched.
func (a *IngressAuthority) SnapshotAge() time.Duration {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.fetched.IsZero() {
		return -1
	}
	return time.Since(a.fetched)
}

// RetryNow ends the backoff after failures and asks at once: the server is known to answer again.
func (a *IngressAuthority) RetryNow() {
	a.mu.Lock()
	a.failures, a.retryAt = 0, time.Time{}
	wake := a.wake
	a.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default: // not started, or a wake is pending
	}
}
