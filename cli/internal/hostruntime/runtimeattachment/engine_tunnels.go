package runtimeattachment

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
)

// engineTunnelPoll is how often the list is refetched without a tunnels event.
const engineTunnelPoll = machineevents.DefaultFallbackInterval

// engineTunnelRetry is how soon it is fetched again after a pass that failed.
const engineTunnelRetry = time.Minute

// TunnelEndpointsServed reports whether every edge of the latest attachment serves this agent's
// tunnels as endpoint routes, and a channel closed when that, or which edges the tunnels are on, changes.
func (s *Service) TunnelEndpointsServed() (bool, <-chan struct{}) {
	s.hubsMu.Lock()
	defer s.hubsMu.Unlock()
	return s.tunnelsServed, s.tunnelsChanged
}

// FetchEngineTunnels returns the active configuration of each of this machine's tunnels that the
// server serves on the endpoint engine (PLAN 3a step 4), and which of the captured routes are gone.
func (s *Service) FetchEngineTunnels(ctx context.Context, captured []string) (out []runtimewire.EngineTunnel, gone []string, returnErr error) {
	op, err := randomID("operation")
	if err != nil {
		return nil, nil, controlFailure(err)
	}
	res, err := s.post(ctx, runtimewire.HostTunnelsPath, op, runtimewire.TunnelsRequest{OperationID: op, Captured: captured})
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if closeErr := res.Body.Close(); closeErr != nil && returnErr == nil {
			out, gone, returnErr = nil, nil, controlFailure(closeErr)
		}
	}()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return nil, nil, controlFailure(errorreport.HTTPStatusFailure(res))
	}
	var envelope struct {
		Data struct {
			Tunnels    []runtimewire.EngineTunnel `json:"tunnels"`
			GoneRoutes []string                   `json:"gone_routes"`
		} `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, connectorprotocol.MaximumSnapshotBytes+1))
	if err != nil || len(raw) > connectorprotocol.MaximumSnapshotBytes {
		return nil, nil, controlFailure(errors.Join(tunnellease.ErrMachineAttachmentSessionInvalid, err))
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, nil, controlFailure(errors.Join(tunnellease.ErrMachineAttachmentSessionInvalid, err))
	}
	if envelope.Data.Tunnels == nil {
		return nil, nil, controlFailure(tunnellease.ErrMachineAttachmentSessionInvalid)
	}
	return envelope.Data.Tunnels, envelope.Data.GoneRoutes, nil
}

// ReportOriginHealth tells the server whether one engine tunnel's route origins are reachable.
func (s *Service) ReportOriginHealth(ctx context.Context, report tunnelmanager.OriginHealthReport) (returnErr error) {
	op, err := randomID("operation")
	if err != nil {
		return controlFailure(err)
	}
	request := runtimewire.OriginHealthRequest{}
	for _, route := range report.Routes {
		request.Routes = append(request.Routes, runtimewire.OriginHealthRoute{TunnelID: report.TunnelID, RouteID: route.RouteID, State: route.State, Code: route.Code, CertificatePin: route.CertificatePin})
	}
	res, err := s.post(ctx, runtimewire.HostTunnelOriginHealthPath, op, request)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
		return controlFailure(errorreport.HTTPStatusFailure(res))
	}
	return nil
}

// EngineTunnels serves this machine's tunnels that ride on its runtime carriers (PLAN 3a step 4):
// each active route is registered on every carrier hub and forwarded to its origin, as the
// tunnel's own connector did. Served tells the tunnel manager, which reconciles every few seconds,
// which tunnels no longer run a connector.
type EngineTunnels struct {
	Service   *Service
	Forwarder tunnelmanager.OriginStreamForwarder
	// Prober checks each route's origin with the same TLS settings as Forwarder.
	Prober tunnelmanager.OriginProber
	// Events, when set, is the machine's tunnels topic; a tunnels change refetches at once.
	Events *machineevents.Subscription
	// Keeper holds the temporary tunnels: one is served only while its owner runs here.
	Keeper *tunnellease.Keeper

	mu             sync.Mutex
	browserIngress tunnelmanager.IngressAuthorityFunc
	// listed is the machine's list as last fetched; tunnels is what of it is served now.
	listed, tunnels map[string]engineTunnel
	// checked holds the on-demand tunnels whose app was asked before they are served, true once it was (appChecked).
	checked map[string]bool
	wake    chan struct{}
	routes  map[engineRouteKey]*engineRoute
	// origins probes each engine tunnel's route origins once (not per hub) and reports changes.
	origins map[string]engineOrigins
	// udp holds the local sockets of the public UDP routes' clients, above the carriers they arrive on.
	udp tunnelmanager.UDPOrigins
	// loopReported is when each route may report its next redirect loop (observeOrigin).
	loopReported map[string]time.Time
	// originInterval overrides the origin probe interval (tests); zero is the default.
	originInterval time.Duration
	// failures reports tunnels this machine cannot fetch or serve, once per failure streak. passFailed is whether
	// the current run pass failed, undecodable whether the last fetched set held a tunnel that could not be decoded
	// (atomic: tests refresh from their own goroutine): a pass that fetched nothing must not end that streak.
	failures                errorreport.Streak
	passFailed, undecodable atomic.Bool
	cancel                  context.CancelFunc
	done                    chan struct{}
}

type engineTunnel struct {
	generation uint64
	hash       string
	restricted bool
	routes     []hoststate.TunnelConfigRoute
	// closed are the ids of routes that are not served now: their published service is gone, or closed to the owner.
	closed []string
	// edges are the nodes the tunnel may be served on (EngineTunnel.EdgeNodeIDs).
	edges []string
	// publicHost is the tunnel's stable hostname, the SNI its origin probe presents for routes without one.
	publicHost string
	// capture is the inspector identity of each route (its generation), so a captured request can be replayed.
	capture map[string]tunnelmanager.CaptureIdentity
	// lease is set while the tunnel is temporary, lazy while it is an on-demand one that is held.
	lease *runtimewire.TunnelLease
	lazy  *tunnellease.LazyLifecycle
}

type engineOrigins struct {
	generation uint64
	hash       string
	stop       func()
}

type engineRouteKey struct {
	hub   *tunnellease.DataCarrierLeaseHub
	route string
}

type engineRoute struct {
	tunnel       string
	config       engineRouteConfig
	registration *tunnellease.DataCarrierLeaseRegistration
	streams      *tunnelmanager.RunningOriginStreams
}

// engineRouteConfig is all a running route is started with. A configuration change that leaves it equal (a rename) does
// not restart the route: that cut its open connections.
type engineRouteConfig struct {
	route      hoststate.TunnelConfigRoute
	restricted bool
	capture    tunnelmanager.CaptureIdentity
	lazy       *tunnellease.LazyLifecycle
}

func (t engineTunnel) routeConfig(route hoststate.TunnelConfigRoute) engineRouteConfig {
	return engineRouteConfig{route: route, restricted: t.restricted, capture: t.capture[route.ID], lazy: t.lazy}
}

// Served reports whether tunnelID is served on the engine now.
func (e *EngineTunnels) Served(tunnelID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.tunnels[tunnelID]
	return ok
}

func (e *EngineTunnels) Start(ctx context.Context) error {
	if e == nil || e.Service == nil || e.Forwarder.Transport == nil || ctx == nil {
		return errors.New("engine tunnels configuration invalid")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.done != nil {
		return errors.New("engine tunnels already started")
	}
	// Without an origin transport every route would be refused at serve time and no tunnel served
	// (dev-099c1c94, 2026-10-26: step 5 dropped the wiring); fail at startup instead.
	if e.Prober == nil || e.Keeper == nil {
		return errors.New("engine tunnels need an origin prober and a keeper of temporary tunnels")
	}
	browserIngress, err := tunnelmanager.NewBrowserIngressAuthority(e.Service.config.ControlURL, e.Service.auth, e.Service.config.Transport)
	if err != nil {
		return err
	}
	e.browserIngress = browserIngress
	e.wake = make(chan struct{}, 1)
	runCtx, cancel := context.WithCancel(ctx)
	e.Forwarder.Transport.Observe = func(observation tunnelmanager.OriginProbeObservation) { e.observeOrigin(runCtx, observation) }
	e.cancel, e.done = cancel, make(chan struct{})
	e.labelFailures()
	go func() { defer safego.Report(); defer close(e.done); e.run(runCtx) }()
	return nil
}

// originLoopReportEvery bounds redirect-loop reports to one per route per period while visitors keep
// looping; the control plane keeps the state for OriginHealthMaxAge (60 s) after the last one.
const originLoopReportEvery = 30 * time.Second

// observeOrigin reports a redirect loop seen on live traffic as the route's origin health, so
// `pb tunnel status` and doctor name it and its fix.
func (e *EngineTunnels) observeOrigin(ctx context.Context, observation tunnelmanager.OriginProbeObservation) {
	if observation.Code != tunnelmanager.OriginRedirectLoop {
		return
	}
	now := time.Now()
	e.mu.Lock()
	tunnelID := ""
	for id, tunnel := range e.tunnels {
		for _, route := range tunnel.routes {
			if route.ID == observation.RouteID {
				tunnelID = id
			}
		}
	}
	if tunnelID == "" || now.Before(e.loopReported[observation.RouteID]) {
		e.mu.Unlock()
		return
	}
	if e.loopReported == nil {
		e.loopReported = map[string]time.Time{}
	}
	e.loopReported[observation.RouteID] = now.Add(originLoopReportEvery)
	e.mu.Unlock()
	go func() {
		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		_ = e.Service.ReportOriginHealth(sendCtx, tunnelmanager.OriginHealthReport{TunnelID: tunnelID, Routes: []tunnelmanager.OriginHealthRoute{{RouteID: observation.RouteID, State: "unreachable", Code: tunnelmanager.OriginRedirectLoop}}})
	}()
}

func (e *EngineTunnels) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	cancel, done := e.cancel, e.done
	e.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *EngineTunnels) run(ctx context.Context) {
	defer e.stopAll()
	again := time.NewTimer(engineTunnelPoll)
	defer again.Stop()
	var events <-chan struct{}
	if e.Events != nil {
		events = e.Events.Changed()
	}
	var fetch engineFetch
	for {
		served, servedChanged := e.Service.TunnelEndpointsServed()
		hubs, hubsChanged := e.Service.Hubs()
		e.pass(ctx, &fetch, served, hubs)
		wait := engineTunnelPoll
		if fetch.due(served) || e.passFailed.Load() || e.undecodable.Load() {
			wait = engineTunnelRetry
		}
		again.Reset(backoff.Spread(wait))
		select {
		case <-ctx.Done():
			return
		case <-servedChanged:
			fetch.ask()
		case <-events:
			fetch.ask()
		case <-again.C:
			fetch.ask()
		case <-hubsChanged:
		case <-e.Keeper.Changed():
		case <-e.wake:
		}
	}
}

// pass fetches the tunnel set when due and serves every route. A pass without a failure, over a set that decoded
// whole, ends a failure streak.
func (e *EngineTunnels) pass(ctx context.Context, fetch *engineFetch, served bool, hubs []*tunnellease.DataCarrierLeaseHub) {
	e.labelFailures()
	e.passFailed.Store(false)
	if fetch.due(served) && e.refresh(ctx, served) {
		fetch.done(served)
	}
	if served {
		e.hold(ctx)
	}
	e.reconcile(ctx, hubs)
	if !e.passFailed.Load() && !e.undecodable.Load() {
		e.failures.Succeed(ctx)
	}
}

// labelFailures names the failure streak; Start does it before run's goroutine, tests that drive pass directly here.
func (e *EngineTunnels) labelFailures() {
	if e.failures.Code == "" {
		e.failures = errorreport.Streak{Component: "paperboat-daemon", Operation: "tunnel", Code: "service_failed"}
	}
}

// engineFetch decides when a round fetches the engine tunnel set: first, after a tunnels event or
// the poll, after the served flag changed since the last good fetch, and after a failed one. The flag
// is compared, not taken from its wake: when it changed together with the hubs (a worker taking over
// at an update), the select took the hub wake, the served wake was lost, and the new worker served
// none of its tunnels until the 5-minute poll (prod 2026-11-17: durable tunnels 502 for minutes).
type engineFetch struct {
	fetched, asked, served bool
}

func (f *engineFetch) due(served bool) bool { return !f.fetched || f.asked || served != f.served }
func (f *engineFetch) ask()                 { f.asked = true }
func (f *engineFetch) done(served bool)     { f.fetched, f.asked, f.served = true, false, served }

// refresh replaces the engine tunnel set; a failed fetch keeps the last good set and reports false.
func (e *EngineTunnels) refresh(ctx context.Context, served bool) bool {
	next := map[string]engineTunnel{}
	undecodable := false
	if served {
		fetchCtx, cancel := context.WithTimeout(ctx, attachmentCheckTimeout)
		var captured []string
		if e.Forwarder.Inspector != nil {
			captured = e.Forwarder.Inspector.Captured()
		}
		list, gone, err := e.Service.FetchEngineTunnels(fetchCtx, captured)
		cancel()
		if err != nil {
			e.fail(ctx, "control_request", err)
			return false
		}
		for _, route := range gone {
			if slices.Contains(captured, route) {
				if err := e.Forwarder.Inspector.Forget(route); err != nil {
					slog.Warn("inspector policy file was not rewritten for a deleted tunnel", "route", route, "error", err)
				}
			}
		}
		for _, item := range list {
			tunnel, err := decodeEngineTunnel(item)
			if err != nil {
				e.fail(ctx, "reconciliation", err)
				undecodable = true
				continue
			}
			next[item.TunnelID] = tunnel
		}
	}
	e.mu.Lock()
	e.listed = next
	if !served {
		e.tunnels = next // while serving, hold decides which of the listed ones are served
	}
	e.mu.Unlock()
	e.undecodable.Store(undecodable)
	return true
}

// hold keeps the listed temporary tunnels whose owner runs here; one whose owner ended, or is not here yet, is not served.
func (e *EngineTunnels) hold(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()
	leased := make(map[string]*tunnellease.LeasedTunnel, len(e.listed))
	for id, tunnel := range e.listed {
		leased[id] = nil
		if tunnel.lease != nil && len(tunnel.routes) == 1 {
			route := tunnel.routes[0]
			leased[id] = &tunnellease.LeasedTunnel{Lease: *tunnel.lease, Target: tunnellease.LeaseTarget{Scheme: route.OriginScheme, Address: route.OriginAddress}}
			if route.HostOverride != nil {
				leased[id].Target.HostHeader = *route.HostOverride
			}
		}
	}
	held := e.Keeper.Sync(leased)
	e.tunnels = make(map[string]engineTunnel, len(e.listed))
	for id, tunnel := range e.listed {
		lazy, ok := held[id]
		if tunnel.lease != nil && !ok {
			continue
		}
		if tunnel.lazy = lazy; lazy != nil && !e.appChecked(ctx, id, tunnel.routes[0]) {
			continue
		}
		if len(tunnel.closed) > 0 { // only now: its lease is held on, for when the service is back
			tunnel.routes = slices.DeleteFunc(slices.Clone(tunnel.routes), func(route hoststate.TunnelConfigRoute) bool { return slices.Contains(tunnel.closed, route.ID) })
		}
		e.tunnels[id] = tunnel
	}
	for id := range e.checked {
		if _, ok := held[id]; !ok {
			delete(e.checked, id)
		}
	}
}

// appChecked asks an on-demand tunnel's app once before the tunnel is served, and reports a dead one first: the visitor
// who opened it is then told so, instead of being sent to an address that answers with an error. Callers hold e.mu.
func (e *EngineTunnels) appChecked(ctx context.Context, tunnelID string, route hoststate.TunnelConfigRoute) bool {
	if done, asked := e.checked[tunnelID]; asked {
		return done
	}
	if e.checked == nil {
		e.checked = map[string]bool{}
	}
	e.checked[tunnelID] = false
	go func() {
		defer safego.Report()
		probeCtx, cancel := context.WithTimeout(ctx, tunnellease.LazyOriginConnectTimeout)
		err := e.Prober.ProbeOrigin(probeCtx, route)
		cancel()
		if err != nil && ctx.Err() == nil {
			_ = tunnelmanager.ReportOriginDown(ctx, e.Service, tunnelID, route.ID, err)
		}
		e.mu.Lock()
		if _, held := e.checked[tunnelID]; held {
			e.checked[tunnelID] = true
		}
		e.mu.Unlock()
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}()
	return false
}

// fail records a failed fetch, decode or route of this pass: the machine's tunnels stay down or stale.
func (e *EngineTunnels) fail(ctx context.Context, stage string, err error) {
	if ctx.Err() != nil {
		return
	}
	e.passFailed.Store(true)
	e.failures.Fail(ctx, stage, err)
}

// decodeEngineTunnel verifies the snapshot against the server's content hash and keeps its active
// routes.
func decodeEngineTunnel(item runtimewire.EngineTunnel) (engineTunnel, error) {
	snapshot, err := hoststate.NewConfigSnapshot(item.TunnelID, item.ConfigGeneration, item.Snapshot)
	if err != nil {
		return engineTunnel{}, err
	}
	if snapshot.ContentHash != item.ConfigContentHash {
		return engineTunnel{}, errors.New("engine tunnel configuration hash differs")
	}
	parsed, err := hoststate.ParseTunnelConfigSnapshot(snapshot.Payload, item.TunnelID, item.ConfigGeneration)
	if err != nil {
		return engineTunnel{}, err
	}
	tunnel := engineTunnel{generation: item.ConfigGeneration, hash: item.ConfigContentHash + strings.Join(item.ClosedRoutes, "\x00"), closed: item.ClosedRoutes, edges: item.EdgeNodeIDs, restricted: parsed.AccessMode != "public", publicHost: strings.TrimPrefix(parsed.StableEndpoint, "https://"), capture: map[string]tunnelmanager.CaptureIdentity{}, lease: item.Lease}
	// Replay re-checks a fresh server decision each time; this expiry only bounds the local binding. It is fixed, so
	// that decoding the same configuration again, or one whose end time changed, gives an equal identity.
	expires := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	for routeID, generation := range item.RouteGenerations {
		tunnel.capture[routeID] = tunnelmanager.CaptureIdentity{ResourceID: routeID, ResourceGeneration: generation, RouteGeneration: generation, TargetGeneration: generation, ExpiresAt: expires}
	}
	if parsed.DesiredState != "active" {
		return tunnel, nil
	}
	for _, route := range parsed.Routes {
		if route.DesiredState == "active" {
			tunnel.routes = append(tunnel.routes, route)
		}
	}
	return tunnel, nil
}

// reconcile serves every active route of every engine tunnel on the live hubs of the tunnel's edges, and stops what is
// no longer wanted. A route whose own configuration changed is restarted.
// An edge the tunnel moves away from stays one of its edges until that edge's drain ends.
func (e *EngineTunnels) reconcile(ctx context.Context, hubs []*tunnellease.DataCarrierLeaseHub) {
	e.mu.Lock()
	defer e.mu.Unlock()
	wanted := map[engineRouteKey]struct{}{}
	for _, hub := range hubs {
		node, _ := hub.Edge()
		for tunnelID, tunnel := range e.tunnels {
			for _, route := range tunnel.routes {
				if !slices.Contains(tunnel.edges, node) {
					continue
				}
				key := engineRouteKey{hub: hub, route: route.ID}
				wanted[key] = struct{}{}
				if current := e.routes[key]; current != nil {
					if reflect.DeepEqual(current.config, tunnel.routeConfig(route)) {
						continue
					}
					stopEngineRoute(current)
					delete(e.routes, key)
				}
				served, err := e.serve(ctx, hub, tunnelID, tunnel, route)
				if err != nil {
					e.fail(ctx, "target_connect", err)
					continue
				}
				e.routes[key] = served
			}
		}
	}
	for key, route := range e.routes {
		if _, ok := wanted[key]; !ok {
			stopEngineRoute(route)
			delete(e.routes, key)
		}
	}
	udp := map[string]hoststate.TunnelConfigRoute{}
	for _, tunnel := range e.tunnels {
		for _, route := range tunnel.routes {
			if route.Protocol == "udp" {
				udp[route.ID] = route
			}
		}
	}
	e.udp.Keep(udp)
	e.reconcileOrigins(ctx)
}

// ProbeOrigin asks the configured prober, or for a UDP route what its live traffic showed.
func (e *EngineTunnels) ProbeOrigin(ctx context.Context, route hoststate.TunnelConfigRoute) error {
	if route.Protocol == "udp" {
		return e.udp.Check(route.ID)
	}
	if !tunnelmanager.RouteTargetAllowed(route) {
		return errors.Join(tunnelmanager.ErrOriginUnavailable, tunnelmanager.ErrOriginBlocked)
	}
	return e.Prober.ProbeOrigin(ctx, route)
}

func (e *EngineTunnels) serve(ctx context.Context, hub *tunnellease.DataCarrierLeaseHub, tunnelID string, tunnel engineTunnel, route hoststate.TunnelConfigRoute) (*engineRoute, error) {
	if e.routes == nil {
		e.routes = map[engineRouteKey]*engineRoute{}
	}
	registration, err := hub.Register(route.ID)
	if err != nil {
		return nil, err
	}
	// The edge confirms an engine route with a connector_ready stream before it serves it; a
	// viewer's stream on a team or private route carries the edge's browser decision, re-checked
	// with the server before the origin is reached (PLAN 3a 4.4).
	forwarder := e.Forwarder
	forwarder.EngineRoutes = true
	forwarder.UDP = &e.udp
	forwarder.IngressAuthority = e.browserIngress
	forwarder.Restricted = tunnel.restricted
	if lazy := tunnel.lazy; lazy != nil {
		forwarder.BeginStream = func(streamCtx context.Context) (context.Context, func()) {
			return lazy.BeginStream(streamCtx, time.Time{})
		}
	}
	if identity, ok := tunnel.capture[route.ID]; ok {
		forwarder.CaptureIdentity = &identity
	}
	streams, err := forwarder.StartFrom(ctx, registration, hub.Identity(), []hoststate.TunnelConfigRoute{route})
	if err != nil {
		_ = registration.Close()
		return nil, err
	}
	return &engineRoute{tunnel: tunnelID, config: tunnel.routeConfig(route), registration: registration, streams: streams}, nil
}

func stopEngineRoute(route *engineRoute) {
	_ = route.registration.Close()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = route.streams.Close(shutdown)
}

func (e *EngineTunnels) stopAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, route := range e.routes {
		stopEngineRoute(route)
		delete(e.routes, key)
	}
	for tunnelID, current := range e.origins {
		current.stop()
		delete(e.origins, tunnelID)
	}
	e.listed, e.tunnels = nil, nil
	e.udp.Keep(nil)
}

// reconcileOrigins keeps one origin prober per served engine tunnel, restarted when its
// configuration changes, so `pb tunnel status` can say the app behind a route stopped.
func (e *EngineTunnels) reconcileOrigins(ctx context.Context) {
	if e.origins == nil {
		e.origins = map[string]engineOrigins{}
	}
	for tunnelID, tunnel := range e.tunnels {
		if current, ok := e.origins[tunnelID]; ok {
			if current.generation == tunnel.generation && current.hash == tunnel.hash {
				continue
			}
			current.stop()
		}
		// The probe presents a public name to loopback/IP https origins, like live traffic does.
		probed := slices.Clone(tunnel.routes)
		for index := range probed {
			if probed[index].MatchHostname == "" {
				probed[index].MatchHostname = tunnel.publicHost
			}
		}
		// A published service is told at once too: the console waits to ask about its certificate.
		checkNow := tunnel.lease != nil || slices.ContainsFunc(probed, func(route hoststate.TunnelConfigRoute) bool { return route.ServiceID != "" })
		stop := tunnelmanager.StartOriginHealth(ctx, tunnelID, probed, e, e.Service, cmp.Or(e.originInterval, originhealth.DefaultProbeInterval), checkNow)
		e.origins[tunnelID] = engineOrigins{generation: tunnel.generation, hash: tunnel.hash, stop: stop}
	}
	for tunnelID, current := range e.origins {
		if _, ok := e.tunnels[tunnelID]; !ok {
			current.stop()
			delete(e.origins, tunnelID)
		}
	}
}
