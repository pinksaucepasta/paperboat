// Package daemoncmd is pb's daemon command: it keeps local names, private access and LAN services in step with the
// account's machines.
package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type Coordinator struct {
	cfg CoordinatorConfig
	// lifeMu guards lifeCancel apart from mu: Stop cancels every running stage before it waits for mu (a reconcile holds mu
	// while a stage runs).
	lifeMu     sync.Mutex
	lifeCancel context.CancelFunc
	// stageParent is the running reconcile's caller ctx (under mu), which every stage's budget derives from.
	stageParent       context.Context
	rpcServer         *daemonrpc.Server
	rpcListener       net.Listener
	rpcBackend        *daemonrpc.LiveDaemonBackend
	errors            chan error
	servicesNudge     chan struct{}
	accessChanged     chan struct{}
	nameClient        guardedNameClient
	ctx               context.Context
	cancel            context.CancelFunc
	mu                sync.Mutex
	running           bool
	routes            map[string]*guardedRoute
	draining          []*guardedRoute // routes a reset stopped accepting on; their forwards still run
	webRoutes         map[string]guardedWebRoute
	connections       chan struct{}
	wg                sync.WaitGroup
	snapshotMu        sync.Mutex
	reconcileErr      error
	inventoryMu       sync.Mutex
	inventoryRevision uint64
	inventoryMachines []api.UserMachine
	inventoryNames    daemonrpc.MachineNames
	inventoryServices []api.MachineServicesMachine
	servicesListedAt  time.Time // when inventoryServices was handed over: a lease is judged then, not on every use
	// claimMachines is every machine of the last complete inventory read, online or not (guarded by mu);
	// the guard releases claims only against it. Nil until the first complete read.
	claimMachines []string
	// portNames is each listed machine's port names and front desk in the selected workspace, and machineAliases how many inventory
	// machines carry each name, from the last ApplyMachines (guarded by mu): browser routes read both.
	portNames      map[string]api.MachineServicesMachine
	machineAliases map[string]int
	shortNames     []string // of services (lanroute.ShortNames)
	// names is which machine each local name means, from the last ApplyNamedMachines (guarded by mu).
	names           daemonrpc.MachineNames
	cleanups        []*generationCleanup
	reportMu        sync.Mutex
	reconcileFailed bool
	// browserTrustReported is set once a browser certificate failure has been recorded.
	browserTrustReported bool
	// browserPending is set while the last reconciliation left browser URLs off because the browser
	// certificate could not be issued or trusted (guarded by mu); it is retried like a failed reconcile.
	browserPending bool
	// overLimit says what of the last reconciliation is above the machine guard's limits and not served on this
	// computer, or "" (guarded by mu). It is not retried: only a smaller account changes it.
	overLimit string
	// sharedNames names the local names more than one machine of one workspace carries, which answer for neither,
	// with those machines, or "" (guarded by mu). Only a rename or a pb switch changes it.
	sharedNames string
	// offlineAliases are the registered names that only say a machine is offline.
	offlineAliases map[string]bool
	// namesRefused is set while the guard refused some machine names of the last reconciliation (guarded by mu).
	namesRefused bool
	// browserPortsPending is set while a per-port browser listener of the last reconciliation could not be
	// bound or started (guarded by mu).
	browserPortsPending bool
	// browserGatewayBusy is set while another program owns a browser gateway port (:80 or :443), so browser URLs
	// are off; browserGatewayOwner names that program when the OS says (both guarded by mu). It is retried like
	// a failed reconcile, so the URLs return by themselves once the port is free.
	browserGatewayBusy  bool
	browserGatewayOwner string
	// browserHTTPBusy is set while another program owns only the gateway's :80: https:// browser URLs work, the
	// http:// links do not (guarded by mu; browserGatewayOwner names the program). Retried like browserGatewayBusy.
	browserHTTPBusy bool
	// retry re-applies the latest snapshot after a failed or incomplete reconciliation (guarded by retryMu).
	retryMu       sync.Mutex
	retryTimer    *time.Timer
	retryAttempt  int
	retryPeers    []*daemonrpc.PeerUpdate
	retryRevision uint64
	// lastPeers/lastRevision are the newest snapshot reconciled; the guard watch re-applies it after the guard
	// restarts (guarded by snapshotMu; haveSnapshot is false until the first reconcile).
	lastPeers    []*daemonrpc.PeerUpdate
	lastRevision uint64
	haveSnapshot bool
	domain       atomic.Pointer[string] // the local access domain, as the machine guard reports it
	// pages is the last listing for the gateway's local pages, read without mu: a reconciliation holds that for long.
	pages   atomic.Pointer[listedPages]
	private privateDomains
}

// connectTimeout bounds connecting to the protected machine-name service and stopping the coordinator.
const connectTimeout = 5 * time.Second

// reconcileTimeout is the default bound for applying one peer snapshot.
const reconcileTimeout = 15 * time.Second

func NewCoordinator(cfg CoordinatorConfig) (*Coordinator, error) {
	if cfg.SocketAddress == "" {
		cfg.SocketAddress = daemonrpc.DefaultSocketAddress()
	}
	if cfg.NameClient != nil && cfg.ConnectNameClient != nil {
		return nil, errors.New("configure either an injected name client or a reconnect factory")
	}
	hasNames := cfg.NameClient != nil || cfg.ConnectNameClient != nil
	if hasNames != (cfg.DialMachine != nil) {
		return nil, errors.New("guarded names require an authenticated machine dialer")
	}
	if cfg.ReconcileTimeout <= 0 {
		cfg.ReconcileTimeout = reconcileTimeout
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = reconcileRetryBase
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = reconcileRetryMax
	}
	coordinator := &Coordinator{
		cfg:           cfg,
		nameClient:    cfg.NameClient,
		rpcBackend:    daemonrpc.NewLiveDaemonBackend(buildinfo.Version),
		routes:        make(map[string]*guardedRoute),
		webRoutes:     make(map[string]guardedWebRoute),
		connections:   make(chan struct{}, 256),
		errors:        make(chan error, 1),
		servicesNudge: make(chan struct{}, 1),
		accessChanged: make(chan struct{}, 1),
	}
	coordinator.rpcBackend.SetAccount(cfg.AccountID, cfg.AccountLabel)
	return coordinator, nil
}

func (c *Coordinator) Start(parent context.Context) (err error) {
	defer func() {
		if err != nil {
			if _, safe := err.(coordinatorError); !safe {
				err = coordinatorFailure("local access coordinator could not start", err)
			}
		}
	}()
	if supportref.FromContext(parent) == "" {
		parent = supportref.WithContext(parent, supportref.New())
	}
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	cleanupErr := c.completedCleanupLocked()
	if len(c.cleanups) > 0 {
		c.mu.Unlock()
		return coordinatorFailure("previous local access cleanup is still running; wait for cleanup, then retry", errCoordinatorCleanupRunning, cleanupErr, parent.Err(), context.Cause(parent))
	}
	if parent.Err() != nil {
		c.mu.Unlock()
		return coordinatorFailure("local access coordinator could not start", parent.Err(), context.Cause(parent), cleanupErr)
	}
	// Completed delayed cleanup no longer blocks a fresh lifecycle, but its
	// original failure remains observable rather than disappearing on restart.
	defer func() { c.observe(parent, "lifecycle", cleanupErr) }()
	c.ctx, c.cancel = context.WithCancel(parent)
	c.lifeMu.Lock()
	c.lifeCancel = c.cancel
	c.lifeMu.Unlock()
	c.mu.Unlock()
	if c.cfg.ConnectNameClient != nil {
		connectCtx, cancel := context.WithTimeout(parent, connectTimeout)
		client, err := c.cfg.ConnectNameClient(connectCtx)
		cancel()
		if err != nil {
			// The protected machine-name service being down must not stop the daemon: a daemon that
			// exits at start is restarted in a loop and can no longer be updated or inspected.
			// It runs degraded without local machine names, and every reconciliation retries the
			// connection until the service returns.
			c.observe(parent, "guard_connect", coordinatorOperationFailure("guard_connect", err))
		} else {
			c.mu.Lock()
			c.nameClient = client
			c.mu.Unlock()
		}
	}
	listener, err := daemonrpc.Listen(c.cfg.SocketAddress)
	if err != nil {
		return coordinatorFailure("daemon socket could not open", err, c.stopStarted())
	}
	server := daemonrpc.NewServer(c.rpcBackend)
	c.mu.Lock()
	c.rpcListener, c.rpcServer, c.running = listener, server, true
	c.mu.Unlock()
	c.wg.Add(2)
	runCtx, watchEvery := c.ctx, guardWatchInterval
	go func() {
		defer safego.Report()
		defer c.wg.Done()
		c.watchGuard(runCtx, watchEvery)
	}()
	go func() {
		defer safego.Report()
		defer c.wg.Done()
		if err := server.Serve(listener); err != nil {
			if runCtx.Err() != nil && coordinatorExpected(err, false) {
				return
			}
			c.observe(runCtx, "listener_accept", err)
			select {
			case c.errors <- coordinatorFailure("daemon RPC listener failed", err):
			default:
			}
		}
	}()
	return nil
}

// ApplyServices projects a fresh announced-service list onto the machines of the last inventory.
func (c *Coordinator) ApplyServices(ctx context.Context, services []api.MachineServicesMachine) error {
	if c == nil {
		return errors.New("local access coordinator is unavailable")
	}
	// Held to the end: with the lock dropped before the apply, a pb switch in between got the old names back.
	c.inventoryMu.Lock()
	defer c.inventoryMu.Unlock()
	if c.inventoryMachines == nil {
		return nil
	}
	return c.applyInventoryLocked(ctx, c.inventoryMachines, services, c.inventoryNames, serverclock.Now())
}

// ApplyHeldServices projects machines under names with the services last listed, whoever listed them; false before the
// first inventory.
func (c *Coordinator) ApplyHeldServices(ctx context.Context, machines []api.UserMachine, names daemonrpc.MachineNames) (bool, error) {
	c.inventoryMu.Lock()
	defer c.inventoryMu.Unlock()
	if c.inventoryMachines == nil {
		return false, nil
	}
	return true, c.applyInventoryLocked(ctx, machines, c.inventoryServices, names, c.servicesListedAt)
}

// ApplyMachines projects machines that are all named in one group (see ApplyNamedMachines).
func (c *Coordinator) ApplyMachines(ctx context.Context, machines []api.UserMachine, services []api.MachineServicesMachine) error {
	return c.ApplyNamedMachines(ctx, machines, services, daemonrpc.NameMachines(namedMachines(machines)))
}

// ApplyNamedMachines projects authenticated, unexpired service discovery when the optional streaming topology
// endpoint is not configured. names says which machine each local name means (the selected workspace's first).
func (c *Coordinator) ApplyNamedMachines(ctx context.Context, machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames) error {
	if c == nil {
		return errors.New("local access coordinator is unavailable")
	}
	c.inventoryMu.Lock()
	defer c.inventoryMu.Unlock()
	return c.applyInventoryLocked(ctx, machines, services, names, serverclock.Now())
}

// applyInventoryLocked projects one inventory whose services were listed at listedAt; c.inventoryMu held.
func (c *Coordinator) applyInventoryLocked(ctx context.Context, machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, listedAt time.Time) error {
	c.mu.Lock()
	parent := c.ctx
	c.mu.Unlock()
	if parent == nil {
		return errors.New("local access coordinator is not running")
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.inventoryMachines, c.inventoryNames = slices.Clone(machines), names
	c.inventoryServices, c.servicesListedAt = services, listedAt
	serviceMachines := lanroute.ServiceMachines(machines, services)
	ambiguous := make(map[string]bool, len(names.Shared))
	for alias := range names.Shared {
		ambiguous[alias] = true
	}
	selected := lanroute.InWorkspace(services, names.Workspace) // only its services, names and front desks are named here
	names.Owner = lanroute.NameServiceMachines(names.Owner, ambiguous, lanroute.ServiceMachines(machines, selected))
	if c.cfg.ObserveServices != nil && c.cfg.ObserveServices(machines, services, names, c.localDomain()) {
		c.wakeInventory()
	}
	serviceNames := lanroute.Names(selected, names.Owner, names.Shared)
	claimMachines := make([]string, 0, len(machines))
	for _, m := range machines {
		if m.ID != "" {
			claimMachines = append(claimMachines, m.ID)
		}
	}
	byID, listed := make(map[string]api.MachineServicesMachine, len(services)), make(map[string]api.MachineServicesMachine, len(services))
	// A listed service stays forwarded until the next list (topic, nudge or idle refresh) or until
	// its machine leaves the inventory; the server's snapshot lease is the host's to renew.
	for i, service := range services {
		if service.ExpiresAt.After(listedAt) {
			byID[service.MachineID], listed[service.MachineID] = service, selected[i]
		}
	}
	for _, service := range byID { // a published LAN host holds a claim like a machine
		for _, lan := range servedLANHosts(service.LANServices, serviceNames) {
			if lan.Port == 0 {
				claimMachines = append(claimMachines, machineguard.ServiceClaimPrefix+lan.ID)
			}
		}
	}
	machineAliases := make(map[string]int, len(machines))
	for _, m := range machines {
		if m.State != "revoked" && m.State != "deleted" { // as the phone's inventory: a gone machine shares no name
			machineAliases[strings.ToLower(m.Alias)]++
		}
	}
	c.mu.Lock()
	c.claimMachines = claimMachines
	c.portNames, c.machineAliases, c.names, c.shortNames = listed, machineAliases, names, lanroute.ShortNames(selected, serviceNames, names.Owner, names.Shared)
	c.mu.Unlock()
	c.pages.Store(&listedPages{byID: listed, owner: names.Owner})
	peers := make([]*daemonrpc.PeerUpdate, 0, len(machines))
	for _, m := range machines {
		if m.AssignedIP == "" || !m.NetworkApproved || !m.Online || m.State != "online" {
			continue
		}
		service, found := byID[m.ID]
		var ports, udpPorts []int32
		if found && service.InstallationGeneration == int64(m.InstallationGeneration) {
			ports, udpPorts = portNumbers(service.Services), portNumbers(service.UDPServices)
		}
		peers = append(peers, &daemonrpc.PeerUpdate{PeerId: m.ID, Alias: m.Alias,
			AssignedIp: m.AssignedIP, Approved: m.NetworkApproved, Online: m.Online, ExportedPorts: ports, UDPPorts: udpPorts, Services: servedLANHosts(service.LANServices, serviceNames)})
	}
	for _, m := range serviceMachines { // no address and no ports: only its services are served here
		peers = append(peers, &daemonrpc.PeerUpdate{PeerId: m.ID, Alias: m.Alias, Approved: true, Online: true, Services: servedLANHosts(byID[m.ID].LANServices, serviceNames)})
	}
	c.inventoryRevision++
	revision := c.inventoryRevision
	return c.reconcileSnapshot(ctx, peers, revision)
}

func portNumbers(services []api.MachineServicePort) []int32 {
	var ports []int32
	for _, service := range services {
		if port := int32(service.Port); port > 0 && port <= 65535 && !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	return ports
}

func (c *Coordinator) reportReconcileError(err error) {
	c.mu.Lock()
	ctx := c.ctx
	c.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	c.reportReconcileFailure(ctx, "reconciliation", err)
}
func (c *Coordinator) reportReconcileFailure(ctx context.Context, stage string, err error) {
	if err == nil {
		return
	}
	c.reportMu.Lock()
	if c.reconcileFailed {
		c.reportMu.Unlock()
		return
	}
	c.reconcileFailed = true
	c.reportMu.Unlock()
	c.observe(ctx, stage, err)
	if c.cfg.ReportReconcileError != nil {
		c.cfg.ReportReconcileError(coordinatorFailure("local machine access reconciliation failed", err))
	}
}

func (c *Coordinator) observe(ctx context.Context, stage string, err error) {
	if err == nil || errorreport.HTTPAttemptObserved(err) {
		return
	}
	if errorreport.ProjectFault(ctx, "paperboat-daemon", "local_gateway", stage, "local_access_failed", err).Outcome == "canceled" {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "local_gateway", stage, "local_access_failed", err)
}

// Closed resources are quiet only at their lifecycle teardown boundary. A
// mixed failure or unresolved tree must retain its independent operational cause.
func coordinatorExpected(err error, eof bool) (expected bool) {
	defer func() {
		if recover() != nil {
			expected = false
		}
	}()
	remaining := 32
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil || remaining == 0 {
			return false
		}
		remaining--
		v := reflect.ValueOf(current)
		switch v.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
			if v.IsNil() {
				return false
			}
		}
		if current == net.ErrClosed || current == os.ErrClosed || current == context.Canceled || (eof && current == io.EOF) {
			return true
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 || len(children) > remaining {
				return false
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapped.Unwrap())
		}
		return false
	}
	return visit(err)
}
func lifecycleCleanup(err error) error {
	if err != nil && coordinatorExpected(err, false) {
		return nil
	}
	return err
}

// Called with c.mu held; cleanup never needs that lock, and remains owned when
// reconciliation returns at its deadline before a listener release completes.
func (c *Coordinator) launchCleanupLocked(work func() error) *generationCleanup {
	result := &generationCleanup{done: make(chan struct{})}
	c.cleanups = append(c.cleanups, result)
	go func() { result.err = work(); close(result.done) }()
	return result
}
func (c *Coordinator) completedCleanupLocked() error {
	var causes []error
	pending := c.cleanups[:0]
	for _, result := range c.cleanups {
		select {
		case <-result.done:
			causes = append(causes, result.err)
		default:
			pending = append(pending, result)
		}
	}
	c.cleanups = pending
	return coordinatorOperationFailure("route_cleanup", coordinatorFailure("local access generation cleanup failed", causes...))
}

func (c *Coordinator) applySnapshot(peers []*daemonrpc.PeerUpdate, revision uint64) {
	c.mu.Lock()
	parent := c.ctx
	c.mu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	_ = c.reconcileSnapshot(parent, peers, revision)
}

func (c *Coordinator) reconcileSnapshot(ctx context.Context, peers []*daemonrpc.PeerUpdate, revision uint64) error {
	c.snapshotMu.Lock()
	defer c.snapshotMu.Unlock()
	return c.reconcileSnapshotLocked(ctx, peers, revision)
}

func (c *Coordinator) reconcileSnapshotLocked(ctx context.Context, peers []*daemonrpc.PeerUpdate, revision uint64) error {
	unchanged := c.haveSnapshot && slices.EqualFunc(c.lastPeers, peers, samePeer)
	c.lastPeers, c.lastRevision, c.haveSnapshot = peers, revision, true
	if unchanged && c.deferToPendingRetry(peers, revision) {
		return c.reconcileErr
	}
	before := c.PendingLocalAccessStep()
	err := c.applySnapshotLocked(ctx, peers, revision)
	c.reconcileErr = err
	if c.PendingLocalAccessStep() != before { // pb doctor reads the inventory snapshot: refresh it now
		c.wakeInventory()
	}
	if err == nil {
		c.reportMu.Lock()
		c.reconcileFailed = false
		c.reportMu.Unlock()
	}
	c.mu.Lock()
	incomplete := err != nil || c.browserPending || c.namesRefused || c.browserPortsPending || c.browserGatewayBusy || c.browserHTTPBusy
	c.mu.Unlock()
	if incomplete {
		c.scheduleReconcileRetry(peers, revision)
	} else {
		c.resetReconcileRetry()
	}
	return err
}

// guardWatchInterval is how often a successful reconciliation checks that the guard connection still answers.
// A restarted guard drops the connection and every lease on it; nothing else tells the daemon, because a
// reconciliation that succeeded schedules no retry (a Linux daemon stayed unregistered until it was restarted).
var guardWatchInterval = 10 * time.Second

func (c *Coordinator) watchGuard(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.checkGuard(ctx)
		}
	}
}

// checkGuard re-applies the latest snapshot when the connected guard no longer answers; the reconcile drops
// the dead client, and its own retry backoff connects to the restarted guard.
func (c *Coordinator) checkGuard(ctx context.Context) {
	c.mu.Lock()
	client := c.nameClient
	c.mu.Unlock()
	if client == nil {
		return // no connection to lose: a failed reconcile is already retrying
	}
	status, err := client.Status(ctx) // bounded by the client; a shorter cut would close a connection that only waits its turn
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		c.mu.Lock()
		if c.nameClient == client {
			c.followPrivateDomainsLocked(ctx, client, status)
		}
		c.mu.Unlock()
		return
	}
	c.snapshotMu.Lock()
	defer c.snapshotMu.Unlock()
	if !c.haveSnapshot {
		return
	}
	_ = c.reconcileSnapshotLocked(ctx, c.lastPeers, c.lastRevision)
}

// Local access setup that fails (machine names, browser aliases, the browser certificate) is retried with
// capped exponential backoff and jitter until it succeeds, instead of waiting for the next topology change.
var (
	reconcileRetryBase = time.Second
	reconcileRetryMax  = time.Minute
)

func (c *Coordinator) scheduleReconcileRetry(peers []*daemonrpc.PeerUpdate, revision uint64) {
	c.retryMu.Lock()
	defer c.retryMu.Unlock()
	c.retryPeers, c.retryRevision = peers, revision // the newest snapshot is the one retried
	if c.retryTimer != nil {
		return
	}
	c.retryAttempt++
	delay := backoff.Retry(c.retryAttempt, c.cfg.RetryBase, c.cfg.RetryMax)
	c.retryTimer = time.AfterFunc(delay, func() {
		c.retryMu.Lock()
		c.retryTimer = nil
		peers, revision := c.retryPeers, c.retryRevision
		c.retryMu.Unlock()
		c.mu.Lock()
		running := c.running
		c.mu.Unlock()
		if running {
			c.applySnapshot(peers, revision)
		}
	})
}

// deferToPendingRetry hands an unchanged snapshot to the retry already waiting out its backoff, so repeated
// snapshots and guard checks do not re-run a failing reconcile faster than the backoff (a Mac's guard and name
// services ran hot in such a loop). A changed snapshot runs at once: it may withdraw access or fix the failure.
func (c *Coordinator) deferToPendingRetry(peers []*daemonrpc.PeerUpdate, revision uint64) bool {
	c.retryMu.Lock()
	defer c.retryMu.Unlock()
	if c.retryTimer == nil {
		return false
	}
	c.retryPeers, c.retryRevision = peers, revision
	return true
}

func samePeer(a, b *daemonrpc.PeerUpdate) bool {
	return (a == nil) == (b == nil) && (a == nil || a.PeerId == b.PeerId && a.Alias == b.Alias &&
		a.AssignedIp == b.AssignedIp && a.Online == b.Online && a.Approved == b.Approved &&
		slices.Equal(a.ExportedPorts, b.ExportedPorts) && slices.Equal(a.UDPPorts, b.UDPPorts) && reflect.DeepEqual(a.Services, b.Services))
}

// PendingLocalAccessStep names the local access step still being retried after the last reconciliation
// reported success with browser URLs off (the browser certificate), or "" when nothing is pending.
func (c *Coordinator) PendingLocalAccessStep() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.namesRefused {
		return "machine_names"
	}
	if c.browserGatewayBusy {
		return "browser_gateway_port"
	}
	if c.browserHTTPBusy {
		return "browser_http_port"
	}
	if c.browserPending {
		return "browser_certificate"
	}
	if c.browserPortsPending {
		return "browser_port_listener"
	}
	if c.overLimit != "" {
		return "machine_limit"
	}
	if c.sharedNames != "" {
		return "machine_name_shared"
	}
	return ""
}

// PendingLocalAccessDetail is what the OS says about the pending step (the program that owns the gateway port),
// or "" when it cannot tell.
func (c *Coordinator) PendingLocalAccessDetail() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.browserGatewayBusy || c.browserHTTPBusy {
		return c.browserGatewayOwner
	}
	if !c.namesRefused && !c.browserPending && !c.browserPortsPending {
		if c.overLimit != "" {
			return c.overLimit
		}
		return c.sharedNames
	}
	return ""
}

func (c *Coordinator) resetReconcileRetry() {
	c.retryMu.Lock()
	defer c.retryMu.Unlock()
	if c.retryTimer != nil {
		c.retryTimer.Stop()
		c.retryTimer = nil
	}
	c.retryAttempt, c.retryPeers = 0, nil
}

// ReconcileStatus reports the latest streaming topology reconciliation. The
// client's Start applies its first snapshot synchronously before readiness.
func (c *Coordinator) ReconcileStatus(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.snapshotMu.Lock()
	defer c.snapshotMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.reconcileErr
}

func (c *Coordinator) applySnapshotLocked(parent context.Context, peers []*daemonrpc.PeerUpdate, revision uint64) error {
	localPeers, skipped := mapPeerSnapshot(peers, machineloopback.DefaultCIDR)
	skipped = coordinatorOperationFailure("machine_snapshot", coordinatorFailure("machine snapshot entries left out of local access", skipped))
	c.mu.Lock()
	namesEnabled := c.nameClient != nil || c.cfg.ConnectNameClient != nil
	c.mu.Unlock()
	if namesEnabled {
		if parent == nil {
			return coordinatorOperationFailure("reconcile", localAccessReason("local access coordinator is not running"))
		}
		// No deadline over the whole reconcile: each stage has its own (stageCtx), so a slow browser stage never
		// spends the native access stages' budget.
		err := c.replaceGuardedRoutes(parent, localPeers)
		if err != nil {
			err = errors.Join(err, skipped)
			c.reportReconcileError(fmt.Errorf("local machine access withdrawn; retry after repairing the machine guard or browser trust: %w", err))
			c.rpcBackend.ApplyPeerSnapshot(nil, revision, nil, daemonrpc.MachineNames{})
			return err
		}
		// RPC status must describe acquired native listeners, while browser URLs can still offer an independently authorized
		// route to an occupied port. The address is the one the guard bound them on, which differs from the server's preferred
		// address when another OS user holds that one.
		c.mu.Lock()
		active := make(map[string]bool)
		bound := make(map[string]string)
		for _, route := range c.routes {
			if route.serviceID != "" { // a published service's address and ports are not its machine's
				continue
			}
			active[route.authorization()] = true
			bound[route.machineID] = route.address.String()
		}
		for _, peer := range localPeers {
			if peer == nil {
				continue
			}
			if address := bound[peer.PeerId]; address != "" {
				peer.AssignedIp = address
			}
			peer.ExportedPorts = slices.DeleteFunc(peer.ExportedPorts, func(port int32) bool { return !active[machineAuthorization(peer.PeerId, int(port), false)] })
			peer.UDPPorts = slices.DeleteFunc(peer.UDPPorts, func(port int32) bool { return !active[machineAuthorization(peer.PeerId, int(port), true)] })
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	names := c.machineNamesLocked(localPeers)
	c.mu.Unlock()
	// A machine known only by a service is not one to connect to: pb status and pb resolve leave it out.
	localPeers = slices.DeleteFunc(localPeers, func(p *daemonrpc.PeerUpdate) bool { return p.GetAssignedIp() == "" })
	c.rpcBackend.ApplyPeerSnapshot(localPeers, revision, c.BrowserURLs(), names)
	c.reportReconcileError(skipped)
	return skipped
}

func (c *Coordinator) Stop() error {
	c.resetReconcileRetry()
	// Cancel first: every reconcile stage ends at once, so mu is free after at most one in-flight certutil write
	// (machineguard nssWriteBudget, 10 s) and a cancelled guard call; cleanup then has connectTimeout (5 s): Stop
	// takes at most ~16 s, under systemd's 60 s stop timeout (TestStopEndsAReconcileStagePromptly).
	c.lifeMu.Lock()
	if c.lifeCancel != nil {
		c.lifeCancel()
	}
	c.lifeMu.Unlock()
	c.mu.Lock()
	// Cleanup's budget starts once mu is held: the wait for an in-flight write above never spends it.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), connectTimeout)
	defer shutdownCancel()
	server, listener, cancel := c.rpcServer, c.rpcListener, c.cancel
	c.rpcServer, c.rpcListener, c.ctx, c.cancel, c.running = nil, nil, nil, nil, false
	routes, webRoutes, nameClient := c.routes, c.webRoutes, c.nameClient
	draining := c.draining
	c.nameClient, c.draining = nil, nil
	c.routes = make(map[string]*guardedRoute)
	c.webRoutes = make(map[string]guardedWebRoute)
	if cancel != nil {
		cancel()
	}
	if server != nil || listener != nil || nameClient != nil || len(routes) > 0 || len(webRoutes) > 0 || len(draining) > 0 {
		c.launchCleanupLocked(func() error {
			var causes []error
			if nameClient != nil {
				causes = append(causes, lifecycleCleanup(nameClient.Close()))
			}
			for _, route := range routes {
				causes = append(causes, route.close())
			}
			for _, route := range draining {
				causes = append(causes, route.close())
			}
			// The daemon is going: an open browser request ends now. Waiting for it held the next daemon, and with it
			// every new private connection, back for the whole budget (5 s of the 7.5 s an update took them away).
			now, cancelNow := context.WithCancel(shutdownCtx)
			cancelNow()
			for _, route := range webRoutes {
				causes = append(causes, lifecycleCleanup(route.proxy.Stop(now)))
			}
			if server != nil {
				server.Stop()
			}
			if listener != nil {
				causes = append(causes, lifecycleCleanup(listener.Close()))
			}
			c.wg.Wait()
			return coordinatorFailure("local access coordinator cleanup failed", causes...)
		})
	}
	pending := slices.Clone(c.cleanups)
	c.mu.Unlock()
	var waitErr error
	var causes []error
	completed := make(map[*generationCleanup]bool, len(pending))
	for _, cleanup := range pending {
		select {
		case <-cleanup.done:
			causes = append(causes, cleanup.err)
			completed[cleanup] = true
		case <-shutdownCtx.Done():
			waitErr = shutdownCtx.Err()
		}
	}
	c.mu.Lock()
	c.cleanups = slices.DeleteFunc(c.cleanups, func(result *generationCleanup) bool { return completed[result] })
	c.mu.Unlock()
	cleanupErr := coordinatorFailure("local access generation cleanup failed", causes...)

	// Unfinished cleanup remains tracked for a later Stop rather than being
	// forgotten or blocking beyond the existing control connection deadline.
	return coordinatorFailure("local access coordinator cleanup failed", cleanupErr, waitErr)
}

// Errors reports a terminal control-sync or daemon RPC listener failure.
func (c *Coordinator) Errors() <-chan error { return c.errors }

// LocalAccessChanged wakes the machine inventory when the pending local access step changes (a retry bound the
// browser gateway again), so pb doctor stops naming a step that has cleared, or the usable exit nodes do.
func (c *Coordinator) LocalAccessChanged() <-chan struct{} { return c.accessChanged }

func (c *Coordinator) wakeInventory() {
	select {
	case c.accessChanged <- struct{}{}:
	default:
	}
}

// ServicesNudge wakes the machine-services refresh early (a browser request for a just-started service).
func (c *Coordinator) ServicesNudge() <-chan struct{} { return c.servicesNudge }

func (c *Coordinator) nudgeServices() {
	select {
	case c.servicesNudge <- struct{}{}:
	default:
	}
}

// awaitBrowserRoute asks for a services refresh and waits, within ctx, until hostname has a route on
// the running gateway.
func (c *Coordinator) awaitBrowserRoute(ctx context.Context, state *browserGatewayState, hostname string) bool {
	c.nudgeServices()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		routes, _ := state.get()
		if _, ok := browserRouteForHostDomain(routes, hostname, c.localDomain()); ok {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// machineNamesLocked is the last inventory's names; a snapshot applied without an inventory read names its own peers.
func (c *Coordinator) machineNamesLocked(peers []*daemonrpc.PeerUpdate) daemonrpc.MachineNames {
	if c.names.Owner != nil {
		return c.names
	}
	named := make([]daemonrpc.NamedMachine, 0, len(peers))
	for _, peer := range peers {
		named = append(named, daemonrpc.NamedMachine{ID: peer.GetPeerId(), Alias: peer.GetAlias()})
	}
	return daemonrpc.NameMachines(named)
}

// namedMachines is the machines that can carry a name: as in the phone's inventory, a revoked or deleted machine
// keeps none, so it never takes a live machine's name.
func namedMachines(machines []api.UserMachine) []daemonrpc.NamedMachine {
	named := make([]daemonrpc.NamedMachine, 0, len(machines))
	for _, m := range machines {
		if m.State != "revoked" && m.State != "deleted" {
			named = append(named, daemonrpc.NamedMachine{ID: m.ID, Alias: m.Alias})
		}
	}
	return named
}
