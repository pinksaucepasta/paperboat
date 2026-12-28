package runtime

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// RuntimeCarrierWorker owns the admissions of agents' runtime carriers and their routes: the
// runtime route (Routes). It also holds the request that names changed tunnel routes (watchTunnelChanges). A successful
// complete pull replaces authority; a failed pull preserves admitted carriers until explicit withdrawal.
// Runtime endpoints authenticate the forwarded helper credential themselves.
type RuntimeCarrierWorker struct {
	Reporter *reporting.Reporter
	Source   control.RuntimeCarrierSource
	Expected *datacarrier.ExpectedAdmissionRegistry
	// CarrierTunnelHost is this node's HTTPS carrier tunnel name ("" when it serves none); an admission may list
	// that tunnel (and no other) after h2 and h3.
	CarrierTunnelHost  string
	Routes             *edgehttp.RuntimeRouteRegistry
	BrowserTerminalHub *edgehttp.BrowserTerminalHub
	// hubCarriers counts the live carriers serving each fence: after a redial two connections hold the same admission,
	// and the end of one must not take the terminals of the other.
	hubMu       sync.Mutex
	hubCarriers map[hubRoute]int
	Interval    time.Duration
	// ChangesInterval is the shortest gap between two tunnel change requests when the server answers at once with nothing
	// new (it does not hold, or is draining); zero disables them, and changed routes then wait for the RouteWorker's
	// own interval.
	ChangesInterval time.Duration
	Timeout         time.Duration
	// Ready, when set, holds every pull and report until the server has recorded this process
	// as ready (NodeWorker.Ready): it refuses them from an unready node.
	Ready <-chan struct{}
	// OnTunnelsChanged, when set, runs when tunnel routes of this edge changed: the RouteWorker pulls them, and would
	// otherwise wait for its control interval.
	OnTunnelsChanged func(changed runtimewire.TunnelChanges)
	// runtimeSet is the latest runtime admissions; only the worker goroutine touches it.
	runtimeSet []runtimewire.Admission
	refused    refusals // likewise
	// runtimeCursor is the server's cursor of the last runtime answer ("" asks for the full set).
	runtimeCursor string
	// OnPull, when set, is told of the first successful runtime pull and of every change in the
	// number of admissions it returned, so a refused carrier can be placed against what the edge held.
	OnPull func(pull uint64, admissions, previous int)
	// pulls counts successful runtime pulls; pulledCount is the size of the last one (worker goroutine only).
	pulls       uint64
	pulledCount int
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	wake        chan struct{}
	// pullWake and pullDone serve RequestPull: pullDone is closed once a pull that began after the
	// request has finished.
	pullWake chan struct{}
	pullDone chan struct{}
	// pulled is closed after the first successful runtime pull (Pulled).
	pulled chan struct{}
	closed bool
	// failedPull is set by a failed runtime pull (a control outage); the first successful one after it opens a
	// reconnect grace until graceUntil. In it a held route the answer merely omits stays, but never longer than
	// reconnectGrace after it was first omitted (omittedAt), however often the grace reopens; graceConfirm pulls
	// again then, so only a route still omitted is detached (make-before-break). A route the server removes
	// explicitly (a delta's Removed, in explicitRemoved) or admits with another identity or revision
	// is detached at once (worker goroutine only).
	failedPull      bool
	graceUntil      time.Time
	graceConfirm    <-chan time.Time
	omittedAt       map[string]time.Time
	explicitRemoved []string
	// reported is what the server stored of the last reports, by route; the next one holds only what differs. fullReportAt
	// is when everything was last sent, reportedAt when anything was (worker goroutine only).
	reported                 map[string]runtimewire.Observation
	fullReportAt, reportedAt time.Time
}

const (
	// fullReportEvery is how often an edge reports every carrier again: the net for a row the server changed by itself.
	fullReportEvery = 2 * time.Minute
	// reportEvery is how long an edge with nothing new stays silent: the server takes one it has not heard from for 2
	// minutes as gone (control_tunnel_nodes.carriers_reported_at).
	reportEvery = 30 * time.Second
)

// reconnectGrace caps how long, after a control outage, a route the first answer omits keeps serving: a
// reconnecting edge's first pull can race its own heartbeat, and the server then answers without its carriers
// (staging drill F21-17, L42).
var reconnectGrace = 15 * time.Second

// Pulled is closed once the first runtime pull installed this process's admissions: a replacement process takes over
// from the one it replaces only after that, so it never denies a route it simply has not loaded yet.
func (w *RuntimeCarrierWorker) Pulled() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pulled == nil {
		w.pulled = make(chan struct{})
	}
	return w.pulled
}

// markPulled closes Pulled once the first pull is applied. Only the worker's own goroutine calls it.
func (w *RuntimeCarrierWorker) markPulled() {
	w.Pulled() // makes the channel
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.pulled:
	default:
		close(w.pulled)
	}
}

// missPullInterval bounds pulls asked for by carriers that matched no admission, so unadmitted
// peers cannot drive control-plane traffic above one pull a second per edge.
const missPullInterval = time.Second

// RequestPull asks for a runtime admission pull now instead of at the next tick and returns a
// channel closed once a pull that began after this call has finished. Concurrent requests share
// one pull. The server hands a machine its admission for this process up to one tick before
// the edge pulls it (prod 2026-11-05: 22 host carriers refused in the 5 s after a restart).
func (w *RuntimeCarrierWorker) RequestPull() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		done := make(chan struct{})
		close(done)
		return done
	}
	if w.pullDone == nil {
		w.pullDone = make(chan struct{})
		if w.pullWake != nil {
			select {
			case w.pullWake <- struct{}{}:
			default:
			}
		}
	}
	return w.pullDone
}

func (w *RuntimeCarrierWorker) Start(ctx context.Context) error {
	if ctx == nil || w.Source == nil || w.Expected == nil || w.Routes == nil || w.Interval <= 0 || w.Timeout <= 0 || w.Interval > 5*time.Minute || w.Timeout > time.Minute {
		return ErrProcessInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil || w.closed {
		return ErrProcessInvalid
	}
	run, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	w.done = make(chan struct{})
	w.wake = make(chan struct{}, 1)
	w.pullWake = make(chan struct{}, 1)
	if w.pullDone != nil {
		w.pullWake <- struct{}{}
	}
	go func() {
		defer safego.Report()
		defer close(w.done)
		if w.Ready != nil {
			select {
			case <-run.Done():
				return
			case <-w.Ready:
			}
		}
		w.reconcile(run, nil)
		if w.ChangesInterval > 0 && w.OnTunnelsChanged != nil {
			watched := make(chan struct{})
			go func() { defer safego.Report(); defer close(watched); w.watchTunnelChanges(run) }()
			defer func() { <-watched }()
		}
		var lastMissPull time.Time
		ticker := time.NewTicker(w.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				w.reconcile(run, nil)
			case <-w.wake:
				w.observe(run)
			case <-w.graceConfirm:
				w.graceConfirm = nil
				w.reconcile(run, nil)
			case <-w.pullWake:
				if wait := time.Until(lastMissPull.Add(missPullInterval)); wait > 0 {
					select {
					case <-run.Done():
						return
					case <-time.After(wait):
					}
				}
				w.mu.Lock()
				done := w.pullDone
				w.pullDone = nil
				w.mu.Unlock()
				lastMissPull = time.Now()
				w.reconcile(run, func() {
					if done != nil {
						close(done)
					}
				})
			}
		}
	}()
	return nil
}

func (w *RuntimeCarrierWorker) detachRoute(r edgehttp.RuntimeRoute, log *removalLog, reason string) {
	log.add(r.RouteID, r.Identity.TunnelID, reason)
	_ = w.Routes.Detach(r.RouteID, r.Identity, r.Revision)
	if w.BrowserTerminalHub != nil {
		w.BrowserTerminalHub.DeactivateRoute(r.RouteID, edgehttp.BrowserTerminalRouteFence{Identity: r.Identity, Revision: r.Revision, AttachmentGeneration: r.AttachmentGeneration})
	}
}

func (w *RuntimeCarrierWorker) detachAdmission(a datacarrier.ExpectedAdmission, server *datacarrier.Server, log *removalLog, reason string) {
	log.add(a.RouteID, a.Identity.TunnelID, reason)
	_ = w.Routes.DetachAdmission(a, server)
	if w.BrowserTerminalHub == nil {
		return
	}
	w.hubMu.Lock()
	defer w.hubMu.Unlock()
	key := hubRoute{a.RouteID, browserTerminalFence(a)}
	if carriers := w.hubCarriers[key]; carriers > 1 {
		w.hubCarriers[key] = carriers - 1
		return
	}
	delete(w.hubCarriers, key)
	w.BrowserTerminalHub.DeactivateRoute(a.RouteID, key.fence)
}

type hubRoute struct {
	routeID string
	fence   edgehttp.BrowserTerminalRouteFence
}

// activateHub opens the route's browser terminals for one more carrier; detachAdmission gives it back.
func (w *RuntimeCarrierWorker) activateHub(a datacarrier.ExpectedAdmission) error {
	w.hubMu.Lock()
	defer w.hubMu.Unlock()
	key := hubRoute{a.RouteID, browserTerminalFence(a)}
	if err := w.BrowserTerminalHub.ActivateRoute(a.RouteID, key.fence); err != nil {
		return err
	}
	if w.hubCarriers == nil {
		w.hubCarriers = map[hubRoute]int{}
	}
	w.hubCarriers[key]++
	return nil
}

func (w *RuntimeCarrierWorker) changed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wake != nil {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// reconcile pulls the runtime admissions and installs them. pulled (if any) runs once the admissions are
// installed, or the pull failed, before the withdrawals and the observation report that follow: a carrier
// handshake waiting for this pull must not also wait for a control plane that answers the report slowly
// (a replacement server's first requests; gated deploys 2026-11-13 refused machines unknown_machine on it).
func (w *RuntimeCarrierWorker) reconcile(parent context.Context, pulled func()) (failure error) {
	defer func() { observeWorkerFailure(parent, w.Reporter, "runtime_admission", failure) }()
	release := func() {}
	if pulled != nil {
		release = sync.OnceFunc(pulled)
		defer release()
	}
	ctx, cancel := context.WithTimeout(parent, w.Timeout)
	defer cancel()
	update, err := w.Source.RuntimeCarrierAdmissions(ctx, w.Expected.NodeID(), w.Expected.ProcessEpoch(), w.runtimeCursor)
	if err != nil {
		w.failedPull, w.runtimeCursor = true, ""
	} else if w.failedPull {
		w.failedPull, w.fullReportAt = false, time.Time{} // the server may have given this edge up meanwhile
		w.graceUntil = time.Now().Add(reconnectGrace)
		if w.graceConfirm == nil {
			w.graceConfirm = time.After(reconnectGrace)
		}
	}
	if err == nil {
		if !update.Complete {
			w.explicitRemoved = update.Removed
		}
		next := mergeAdmissions(w.runtimeSet, update)
		logAdmissionRemovals(w.runtimeSet, next, update)
		w.runtimeSet = next
		w.runtimeCursor = update.Cursor
		if err = w.install(ctx); err != nil {
			return err
		}
		w.pulls++
		w.markPulled()
		if w.OnPull != nil && (w.pulls == 1 || len(w.runtimeSet) != w.pulledCount) {
			w.OnPull(w.pulls, len(w.runtimeSet), w.pulledCount)
		}
		w.pulledCount = len(w.runtimeSet)
	}
	release()
	w.withdraw()
	w.observe(parent)
	return err
}

// tunnelChangesWait is how long the server may hold a tunnel change request that has nothing to report: long enough that
// an idle edge makes ~2 requests a minute.
const tunnelChangesWait = runtimewire.MaximumChangeWaitMilliseconds * time.Millisecond

// watchTunnelChanges keeps one request at the server that is answered the moment a tunnel route of this edge changes, so a
// new tunnel is served on every edge together. After a failure it asks again an Interval later, so a failing server is
// not hammered; an answer with nothing new that came at once waits out ChangesInterval.
func (w *RuntimeCarrierWorker) watchTunnelChanges(ctx context.Context) {
	for since := ""; ctx.Err() == nil; {
		wait := tunnelChangesWait
		if since == "" {
			wait = 0
		}
		started := time.Now()
		request, cancel := context.WithTimeout(ctx, wait+w.Timeout)
		changes, err := w.Source.TunnelChanges(request, w.Expected.NodeID(), w.Expected.ProcessEpoch(), since, wait)
		cancel()
		observeWorkerFailure(ctx, w.Reporter, "tunnel_changes", err)
		pause := time.Duration(0)
		switch {
		case err != nil:
			pause = w.Interval
		case changes.Everything || len(changes.RouteIDs) > 0:
			since = changes.Cursor
			slog.Info("tunnel_routes_changed", "routes", len(changes.RouteIDs), "everything", changes.Everything)
			w.OnTunnelsChanged(changes)
		default:
			since = changes.Cursor
			pause = w.ChangesInterval - time.Since(started)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// mergeAdmissions applies a full set or a delta to the current admissions, sorted by route id.
func mergeAdmissions(current []runtimewire.Admission, update control.AdmissionUpdate) []runtimewire.Admission {
	byRoute := map[string]runtimewire.Admission{}
	if !update.Complete {
		for _, a := range current {
			byRoute[a.Binding.RouteID] = a
		}
	}
	for _, id := range update.Removed {
		delete(byRoute, id)
	}
	for _, a := range update.Admissions {
		byRoute[a.Binding.RouteID] = a
	}
	next := make([]runtimewire.Admission, 0, len(byRoute))
	for _, a := range byRoute {
		if !update.Complete {
			a.ExpiresAt = update.ExpiresAt
		}
		next = append(next, a)
	}
	sort.Slice(next, func(i, j int) bool { return next[i].Binding.RouteID < next[j].Binding.RouteID })
	return next
}

// detachReason names why a held route is detached: no longer expected, or expected with another admission.
func detachReason(expected bool) string {
	if expected {
		return "admission_changed"
	}
	return "not_expected"
}

// logAdmissionRemovals logs each route of current that next drops: one the server answered
// as removed (a delta) or one missing from a full set.
func logAdmissionRemovals(current, next []runtimewire.Admission, update control.AdmissionUpdate) {
	kept := make(map[string]bool, len(next))
	for _, a := range next {
		kept[a.Binding.RouteID] = true
	}
	reason := "server_removed"
	if update.Complete {
		reason = "absent_from_full_set"
	}
	removed := removalLog{msg: "runtime_admission_removed"}
	for _, a := range current {
		if !kept[a.Binding.RouteID] {
			removed.add(a.Binding.RouteID, a.Binding.TunnelID, reason)
		}
	}
	removed.flush()
}

// install makes the expected admissions the latest runtime set. An admission this edge cannot take is left out and reported.
func (w *RuntimeCarrierWorker) install(ctx context.Context) error {
	now := time.Now().UTC()
	expected := make([]datacarrier.ExpectedAdmission, 0, len(w.runtimeSet))
	var leftOut []string
	var cause error
	for _, value := range w.runtimeSet {
		a, err := control.ExpectedRuntimeAdmissionOnNode(value, w.Expected.NodeID(), w.Expected.ProcessEpoch(), w.CarrierTunnelHost, now)
		if err != nil {
			leftOut, cause = append(leftOut, value.Binding.RouteID), err
			continue
		}
		expected = append(expected, a)
	}
	if len(leftOut) != 0 && len(expected) == 0 {
		return cause // not one bad entry (this node's clock or carrier certificate): what the edge holds stays
	}
	w.refused.report(ctx, w.Reporter, "runtime_admission", "machine_connections_left_out", leftOut, cause)
	return w.Expected.Replace(w.keepOmitted(expected, now), now)
}

// keepOmitted adds to a new expected set, while the reconnect grace is open, the admitted routes it merely omits:
// installing the set without them would detach them at once (Handle follows the expected set). Each stays at most
// reconnectGrace after it was first omitted, however often the grace reopens; graceConfirm pulls again then. A
// route the server removed explicitly, or that the new set lists (with whatever identity or revision), is not kept.
func (w *RuntimeCarrierWorker) keepOmitted(expected []datacarrier.ExpectedAdmission, now time.Time) []datacarrier.ExpectedAdmission {
	explicit := w.explicitRemoved
	w.explicitRemoved = nil
	omitted := map[string]time.Time{}
	defer func() { w.omittedAt = omitted }()
	if !now.Before(w.graceUntil) {
		return expected
	}
	listed := make(map[string]struct{}, len(expected))
	for _, a := range expected {
		listed[a.RouteID] = struct{}{}
	}
	held := removalLog{msg: "runtime_route_held_after_reconnect"}
	defer held.flush()
	for _, a := range w.Expected.Snapshot() {
		if !a.Admitted {
			continue
		}
		if _, ok := listed[a.RouteID]; ok {
			continue
		}
		if slices.Contains(explicit, a.RouteID) {
			continue
		}
		first, seen := w.omittedAt[a.RouteID]
		if !seen {
			first = now
		}
		if now.Sub(first) >= reconnectGrace || a.Validate(now, w.Expected.NodeID()) != nil {
			continue
		}
		omitted[a.RouteID] = first
		listed[a.RouteID] = struct{}{}
		expected = append(expected, a)
		held.add(a.RouteID, a.Identity.TunnelID, "omitted_after_reconnect")
		if w.graceConfirm == nil {
			w.graceConfirm = time.After(reconnectGrace - now.Sub(first))
		}
	}
	return expected
}

// withdraw detaches routes the expected admissions no longer allow. Credential expiry during an
// outage never revokes an admitted carrier: only a successful pull changes the set.
func (w *RuntimeCarrierWorker) withdraw() {
	detached := removalLog{msg: "runtime_route_detached"}
	defer detached.flush()
	allowed := map[string]datacarrier.ExpectedAdmission{}
	for _, a := range w.Expected.Snapshot() {
		if a.Admitted {
			allowed[a.RouteID] = a
		}
	}
	for _, r := range w.Routes.Snapshot() {
		a, ok := allowed[r.RouteID]
		if !ok || a.Identity != r.Identity || a.AttachmentGeneration != r.AttachmentGeneration || a.RouteRevision != r.Revision {
			// A route a newer attachment of the same machine took over stays until that carrier
			// attaches it here (make-before-break at a worker handover; see datacarrier.supersededBy).
			if w.Expected.Superseded(r.Identity, r.RouteID, time.Now().UTC()) {
				continue
			}
			w.detachRoute(r, &detached, detachReason(ok))
		}
	}
}

// observe reports the carriers whose state is not what the server stored last. It used to send all of
// them on every tick and every change, 0.17 of the 0.85 database cores that 7,500 resting machines cost.
func (w *RuntimeCarrierWorker) observe(parent context.Context) (failure error) {
	defer func() { observeWorkerFailure(parent, w.Reporter, "runtime_observation", failure) }()
	now := time.Now()
	full := now.Sub(w.fullReportAt) >= fullReportEvery
	kept := map[string]runtimewire.Observation{}
	observations := make([]runtimewire.Observation, 0)
	for _, a := range w.Expected.Snapshot() {
		r, ok := w.Routes.Route(a.RouteID)
		ready := ok && r.Identity == a.Identity && r.AttachmentGeneration == a.AttachmentGeneration && r.Revision == a.RouteRevision
		if ready {
			select {
			case <-r.Server.Done():
				ready = false
			default:
			}
		}
		o := runtimewire.Observation{RouteID: a.RouteID, SessionID: a.Identity.SessionID, AttachmentGeneration: a.AttachmentGeneration, Ready: ready}
		if kept[a.RouteID] = o; full || w.reported[a.RouteID] != o {
			observations = append(observations, o)
		}
	}
	if len(observations) == 0 && now.Sub(w.reportedAt) < reportEvery {
		w.reported = kept
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, w.Timeout)
	defer cancel()
	unsaved, err := w.Source.ObserveRuntimeCarriers(ctx, w.Expected.NodeID(), w.Expected.ProcessEpoch(), observations)
	for _, route := range unsaved {
		delete(kept, route)
	}
	w.reported = kept
	if err == nil {
		w.reportedAt = now
		if full {
			w.fullReportAt = now
		}
	}
	return err
}

func (w *RuntimeCarrierWorker) Handle(ctx context.Context, server *datacarrier.Server) error {
	if ctx == nil || server == nil {
		return ErrProcessInvalid
	}
	attached := map[string]datacarrier.ExpectedAdmission{}
	var outputErrors chan error
	// drainEnd is set while the host's goaway lasts.
	var drainEnd <-chan time.Time
	defer func() {
		// Why the carrier went, so a stream cut can be tied to it (the host logs its own side).
		cause, cut, age := server.End()
		if cause == "" { // the handler stops while the carrier is still open (a sibling worker ended)
			cause, cut = "handler_stopped", server.ActiveStreams()
		}
		for _, a := range attached {
			slog.Info("runtime_carrier_ended", "route_id", a.RouteID, "routes", len(attached), "cause", cause, "open_streams", cut, "age", age.String())
			break
		}
		detached := removalLog{msg: "runtime_route_detached"}
		for _, a := range attached {
			w.detachAdmission(a, server, &detached, "carrier_closed")
		}
		detached.flush()
		w.changed()
	}()
	for {
		// Woken by a change of the expected admissions or the next expiry, not polled (audit T2).
		changes := w.Expected.Changed()
		desired := map[string]datacarrier.ExpectedAdmission{}
		var nextExpiry time.Time
		moved := false
		for _, a := range w.Expected.ForIdentity(server.Identity(), time.Now().UTC()) {
			desired[a.RouteID] = a
			moved = moved || a.Draining
			// Only a future expiry is a reason to wake; a past one stays until the next change.
			if a.ExpiresAt.After(time.Now()) && (nextExpiry.IsZero() || a.ExpiresAt.Before(nextExpiry)) {
				nextExpiry = a.ExpiresAt
			}
		}
		if server.SetMoved(moved) {
			slog.Info("runtime_carrier_moved", "tunnel_id", server.Identity().TunnelID, "draining", moved, "open_streams", server.ActiveStreams())
		}
		changed := false
		detached := removalLog{msg: "runtime_route_detached"}
		for key, a := range attached {
			next, ok := desired[key]
			if ok {
				previous := a
				previous.ExpiresAt = next.ExpiresAt
				if runtimeAdmissionEqual(previous, next) {
					if err := w.Routes.AttachAdmission(next, server); err == nil {
						attached[key] = next
						continue
					} else {
						logRuntimeAttachFailure(next, err)
					}
				}
			}
			if !ok || !runtimeAdmissionEqual(a, next) {
				w.detachAdmission(a, server, &detached, detachReason(ok))
				delete(attached, key)
				changed = true
			}
		}
		detached.flush()
		for key, a := range desired {
			if _, ok := attached[key]; !ok {
				if err := w.Routes.AttachAdmission(a, server); err != nil {
					logRuntimeAttachFailure(a, err)
				} else {
					if w.BrowserTerminalHub != nil {
						if err := w.activateHub(a); err != nil {
							_ = w.Routes.DetachAdmission(a, server)
							continue
						}
					}
					attached[key] = a
					changed = true
				}
			}
		}
		if w.BrowserTerminalHub != nil && outputErrors == nil {
			outputErrors = make(chan error, 1)
			go func() { defer safego.Report(); outputErrors <- w.BrowserTerminalHub.ServeCarrier(ctx, server) }()
		}
		if changed {
			w.changed()
		}
		wait := handlerRecheck
		if !nextExpiry.IsZero() {
			wait = min(max(time.Until(nextExpiry), handlerMinimumWait), handlerRecheck)
		}
		timer := time.NewTimer(wait)
		draining := server.Draining()
		if drainEnd != nil {
			draining = nil
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-server.Done():
			timer.Stop()
			return nil
		case <-changes:
		case <-timer.C:
		case <-draining:
			// The host is going away (T10). Its routes stay: the transports send new requests to
			// another live carrier of the route first and use this one only while it is the last,
			// so a worker handover loses no request before the new carrier attaches (cloudflared
			// unregisters a connection and serves on until its grace period ends). Open streams
			// finish. When the goaway ends the carrier is a normal one again.
			timer.Stop()
			drainEnd = time.After(max(time.Until(server.DrainUntil()), 0))
		case <-drainEnd:
			timer.Stop()
			drainEnd = nil
			if !server.EndDrain(time.Now()) && !server.DrainUntil().IsZero() {
				drainEnd = time.After(max(time.Until(server.DrainUntil()), 0))
			}
		case err := <-outputErrors:
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}

// A carrier handler rechecks its admissions on a change, at the next expiry (not sooner than
// handlerMinimumWait), and at least every handlerRecheck.
const (
	handlerMinimumWait = 100 * time.Millisecond
	handlerRecheck     = 30 * time.Second
)

func (w *RuntimeCarrierWorker) Shutdown(ctx context.Context) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// Clear authorization first to prevent a live carrier reattaching during stop.
	admissions := w.Expected.Snapshot()
	_ = w.Expected.Close()
	err := w.Routes.Close()
	if w.BrowserTerminalHub != nil {
		err = errors.Join(err, w.BrowserTerminalHub.Close())
	}
	observations := make([]runtimewire.Observation, 0, len(admissions))
	for _, a := range admissions {
		observations = append(observations, runtimewire.Observation{RouteID: a.RouteID, SessionID: a.Identity.SessionID, AttachmentGeneration: a.AttachmentGeneration})
	}
	observeCtx, cancelObserve := context.WithTimeout(ctx, w.Timeout)
	defer cancelObserve()
	_, observeErr := w.Source.ObserveRuntimeCarriers(observeCtx, w.Expected.NodeID(), w.Expected.ProcessEpoch(), observations)
	return errors.Join(err, observeErr)
}

func browserTerminalFence(admission datacarrier.ExpectedAdmission) edgehttp.BrowserTerminalRouteFence {
	return edgehttp.BrowserTerminalRouteFence{Identity: admission.Identity, Revision: admission.RouteRevision, AttachmentGeneration: admission.AttachmentGeneration}
}

// runtimeAdmissionEqual compares two admissions apart from their expiry and admitted flag.
func runtimeAdmissionEqual(left, right datacarrier.ExpectedAdmission) bool {
	left.ExpiresAt = time.Time{}
	right.ExpiresAt = time.Time{}
	left.Admitted = false
	right.Admitted = false
	left.Draining, right.Draining = false, false // a carrier's state (Server.SetMoved), not the route's: its streams go on
	return left == right
}

// The carrier stays connected while its route is refused; this line names the route and the reason.
func logRuntimeAttachFailure(a datacarrier.ExpectedAdmission, err error) {
	if !attachFailureIsRefusal(err) {
		return
	}
	edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityWarn, "runtime_route_attach_refused", sharedtelemetry.OutcomeRejected, "route_id", a.RouteID, "host_id", a.Identity.HostID, "session_id", a.Identity.SessionID, "attachment_generation", a.AttachmentGeneration, "error", err.Error())
}

// attachFailureIsRefusal is false for a registry that closed because this process is shutting down:
// no host was refused, and a replaced process logged 24 such lines at its last millisecond during the
// 2026-11-05 handover, which the deploy gate counts as refused route attaches.
func attachFailureIsRefusal(err error) bool {
	return !errors.Is(err, edgehttp.ErrRuntimeRouteRegistryClosed)
}
