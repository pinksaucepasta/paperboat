package daemoncmd

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// mapPeerSnapshot maps every peer's address into this computer's loopback range. A peer whose address is invalid or
// cannot be mapped is left out and reported in the returned error; the other peers keep their access (one bad entry
// used to withdraw every route).
func mapPeerSnapshot(peers []*daemonrpc.PeerUpdate, cidr string) ([]*daemonrpc.PeerUpdate, error) {
	if cidr == "" {
		cidr = machineloopback.DefaultCIDR
	}
	mapped := make([]*daemonrpc.PeerUpdate, 0, len(peers))
	var skipped []error
	for _, peer := range peers {
		if peer == nil {
			continue
		}
		copyPeer := peer.Clone()
		if strings.TrimSpace(peer.GetAssignedIp()) != "" {
			canonical, err := netip.ParseAddr(peer.GetAssignedIp())
			if err != nil {
				skipped = append(skipped, coordinatorFailure("machine snapshot contains an invalid assigned address", localAccessReason("a machine's address is not an IP address"), err))
				continue
			}
			local, err := machineloopback.MapCanonical(canonical, cidr)
			if err != nil {
				// A server older than this pb (before migration 565) still leases 127.100.0.x: pb doctor says so.
				skipped = append(skipped, coordinatorFailure("machine snapshot address could not be mapped", localAccessReason("a machine's address is outside the machine block 127.100.1.1 - 127.100.127.254"), err))
				continue
			}
			copyPeer.AssignedIp = local.String()
		}
		mapped = append(mapped, copyPeer)
	}
	return mapped, errors.Join(skipped...)
}

// localDomain is the domain this computer's local access names live under.
func (c *Coordinator) localDomain() string {
	if domain := c.domain.Load(); domain != nil {
		return *domain
	}
	return ""
}

// resolveLocalDomainLocked reads the local access domain from the machine guard,
// the only owner of it, on every reconcile: a reinstall or a domain change is
// followed without restarting the daemon, and no stale copy can disagree with
// the guard's own name validation.
func (c *Coordinator) resolveLocalDomainLocked(ctx context.Context, nameClient guardedNameClient) error {
	status, err := nameClient.Status(ctx)
	if err != nil {
		return coordinatorOperationFailure("guard_status", err)
	}
	domain, err := splitdns.NormalizeBrowserDomain(status.BrowserDomain)
	if err != nil {
		return coordinatorFailure("This computer has no local access domain; run pb install again.", err)
	}
	c.domain.Store(&domain)
	return nil
}

func (c *Coordinator) connectGuardLocked(ctx context.Context) (guardedNameClient, error) {
	if c.nameClient != nil {
		return c.nameClient, nil
	}
	if c.cfg.ConnectNameClient == nil {
		return nil, coordinatorOperationFailure("guard_connect", localAccessReason("protected machine-name service is unavailable"))
	}
	connected, err := c.cfg.ConnectNameClient(ctx)
	if err != nil {
		return nil, coordinatorOperationFailure("guard_connect", err)
	}
	c.nameClient = connected
	return connected, nil
}

// transientGuardFailure is a guard that stopped answering (timeout or closed connection), as when it restarts;
// a refusal or the reconcile's own cancellation is not retried. Prior art: netbird
// client/internal/routemanager/systemops/systemops_bsd.go retryFetchRIB retries only a named transient error.
func transientGuardFailure(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	for _, disconnect := range guardDisconnectErrors {
		if errors.Is(err, disconnect) {
			return true
		}
	}
	var netErr net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		(errors.As(err, &netErr) && netErr.Timeout())
}

// guardCallBudget bounds one guard call of the browser gateway (Acquire, Certificate) on its own.
const guardCallBudget = 5 * time.Second

// stageCtx is one reconcile stage's budget: it ends with the reconcile's caller (its deadline or cancellation), with
// Stop (the coordinator's lifetime) and after timeout, never with an earlier stage's spent budget. c.mu is held.
func (c *Coordinator) stageCtx(timeout time.Duration) (context.Context, context.CancelFunc) {
	if c.ctx == nil || c.stageParent == nil || c.ctx.Err() != nil { // AfterFunc on a done ctx fires only later
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // not reconciling: every stage ends before it starts
		return ctx, cancel
	}
	ctx, cancel := context.WithTimeout(c.stageParent, timeout)
	stop := context.AfterFunc(c.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

func (c *Coordinator) replaceGuardedRoutes(ctx context.Context, peers []*daemonrpc.PeerUpdate) (err error) {
	c.mu.Lock()
	defer func() {
		// The step is the failed stage's own, before a finished cleanup's failure joins it.
		err = coordinatorFailure("local machine access reconciliation failed", localAccessStepped(err), c.completedCleanupLocked())
		c.mu.Unlock()
	}()
	if c.ctx == nil {
		return localAccessReason("local access coordinator is not running")
	}
	// Each stage has its own budget (stageCtx), so a slow stage never spends a later one's; the caller's ctx and
	// Stop end them all.
	c.stageParent = ctx
	defer func() { c.stageParent = nil }()
	stage, cancelStage := c.stageCtx(c.cfg.ReconcileTimeout)
	defer cancelStage()
	err = c.replaceGuardedRoutesLocked(stage, peers)
	// Only the caller's end or Stop rules out a retry, never a failed stage's own budget: the failed step may be a
	// later stage than the first.
	// A guard that restarted (an update or self-heal replaced it) or answered too slowly leaves this connection
	// dead (the failed step dropped it): on a timeout or closed connection, dial once more within this reconcile.
	var op coordinatorOperationError
	if err != nil && c.cfg.ConnectNameClient != nil && transientGuardFailure(ctx, err) && c.ctx.Err() == nil && errors.As(err, &op) &&
		(op.LocalAccessStep() == "guard_status" || op.LocalAccessStep() == "native_listener") {
		diagnosticlog.TryWarn("machine guard did not answer; dialing it again", "error", err)
		// The failed attempt spent most of its budget: the retry gets a full one of its own, ended by Stop.
		retryCtx, cancel := c.stageCtx(c.cfg.ReconcileTimeout)
		defer cancel()
		c.resetNameGenerationLocked(retryCtx)
		err = c.replaceGuardedRoutesLocked(retryCtx, peers)
	}
	return err
}

func (c *Coordinator) replaceGuardedRoutesLocked(ctx context.Context, peers []*daemonrpc.PeerUpdate) error {
	// Withdrawal first: forwards kept across a reset are cut as soon as a snapshot no longer authorizes their
	// machine and port, whether or not the guard can be reached to rebuild the listeners below.
	c.cutWithdrawnDrainingLocked(ctx, peers)
	nameClient, err := c.connectGuardLocked(ctx)
	if err != nil {
		return err
	}
	if err := c.resolveLocalDomainLocked(ctx, nameClient); err != nil {
		c.resetNameGenerationLocked(ctx)
		return err
	}
	// pb reset re-pairs a machine as a new record at the old record's server address. Close the listeners of
	// machines that left the snapshot and release their claims before acquiring, so the new record gets the
	// address pb machine list shows (smoke 1127: the guard still saw the old claim active and gave .37, not .29).
	present := make(map[string]bool, len(peers))
	for _, peer := range peers {
		if peer != nil {
			present[peer.GetPeerId()] = true
		}
	}
	var gone []*guardedRoute
	for key, route := range c.routes {
		if !present[route.machineID] {
			gone = append(gone, route)
			delete(c.routes, key)
		}
	}
	if len(gone) > 0 {
		cleanup := c.launchCleanupLocked(func() error {
			var causes []error
			// One policy change for all of them, as for the removed routes below (350 ms per listener at 1000 machines).
			if batch, ok := nameClient.(interface {
				ReleaseMachines(context.Context, []netip.AddrPort) error
			}); ok && len(gone) > 1 {
				var listeners []netip.AddrPort
				for _, route := range gone {
					listeners = append(listeners, netip.AddrPortFrom(route.address, uint16(route.port)))
				}
				causes = append(causes, lifecycleCleanup(batch.ReleaseMachines(ctx, listeners)))
			}
			for _, route := range gone {
				causes = append(causes, route.close())
			}
			return coordinatorFailure("removed local routes could not close", causes...)
		})
		select {
		case <-cleanup.done:
		case <-ctx.Done():
			c.resetNameGenerationLocked(ctx)
			return coordinatorOperationFailure("route_cleanup", errors.Join(ctx.Err(), context.Cause(ctx)))
		}
	}
	c.replaceClaimsLocked(ctx, nameClient)
	wanted := make(map[string]*guardedRoute)
	wantedWeb := make(map[string]guardedWebRoute)
	names := make(map[string]netip.Addr)
	aliasSet := browserAliasSet{names: make(map[string]string)}
	aliases, aliasesRefused := aliasSet.names, false
	browserRoutes := make(map[string]splitdns.BrowserRoute)
	conflictedPorts, firstConflictedPort := 0, 0
	machineNames := c.machineNamesLocked(peers)
	servicePeers := peers // a machine with services and no ports of its own still serves them
	peers, skippedMachines, skippedPorts := routableWithinLimits(peers)
	var topLevel [][2]string // top-level name, numeric hostname of its port
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		alias := peer.GetAlias()
		ip, err := netip.ParseAddr(peer.GetAssignedIp())
		if err != nil {
			continue
		}
		hostname := strings.ToLower(alias) + "." + c.localDomain()
		named := machineNames.Owner[strings.ToLower(alias)] == peer.GetPeerId()
		ports := peer.GetExportedPorts()
		if len(ports) == 0 {
			continue
		}
		_, localCertificates := nameClient.(interface {
			Certificate(context.Context, string) (machineguard.CertificateBundle, error)
		})
		browserReady := c.cfg.IssueCertificate != nil || localCertificates
		if browserReady && named {
			// Names come from the server's service list, for listed ports only: a name grants no access.
			listed := c.portNames[peer.GetPeerId()]
			frontDesk := listed.FrontDesk.Port
			if frontDesk == 0 {
				frontDesk = 80
			}
			lower := strings.ToLower(alias)
			for _, named := range listed.PortNames { // a name whose port the machine does not publish gets no route
				if !slices.Contains(ports, int32(named.Port)) {
					errorreport.CaptureGateway(ctx, errorreport.GatewayRoute, "not_found", nil)
				}
			}
			for _, raw := range ports {
				port := int(raw)
				name, err := splitdns.BrowserHostname(alias, port, c.localDomain())
				if err != nil {
					c.resetNameGenerationLocked(ctx)
					return coordinatorOperationFailure("browser_aliases", err)
				}
				if _, exists := browserRoutes[name]; exists {
					c.resetNameGenerationLocked(ctx)
					return coordinatorOperationFailure("browser_aliases", localAccessReason("two browser routes share one name"))
				}
				if !aliasSet.add(name, splitdns.BrowserGatewayHostname) {
					continue
				}
				browserRoutes[name] = splitdns.BrowserRoute{Address: ip, Port: port, MachineID: peer.GetPeerId(), HTTPS: port == 443}
				if port == frontDesk {
					pattern, err := splitdns.BrowserWildcardPattern(lower, c.localDomain())
					if err != nil {
						c.resetNameGenerationLocked(ctx)
						return coordinatorOperationFailure("browser_aliases", err)
					}
					if aliasSet.add(pattern, name) {
						desk := browserRoutes[name]
						desk.HTTPS = listed.FrontDesk.Scheme == "https" || listed.FrontDesk.Scheme == "" && port == 443
						browserRoutes[pattern] = desk
					}
				}
				for _, named := range listed.PortNames {
					if named.Port != port {
						continue
					}
					namedHost := named.Name + "." + lower + "." + c.localDomain()
					if _, label, err := splitdns.ParseBrowserHostname(namedHost, c.localDomain()); err != nil || label == "" || splitdns.NumericBrowserLabel(label) {
						errorreport.CaptureGateway(ctx, errorreport.GatewayRoute, "invalid_argument", nil)
						continue // the server validates names; a name this computer cannot use is left out alone
					}
					if _, exists := browserRoutes[namedHost]; !exists && aliasSet.add(namedHost, name) {
						browserRoutes[namedHost] = browserRoutes[name]
					}
				}
				for _, named := range listed.TopLevelNames {
					if named.Port == port {
						topLevel = append(topLevel, [2]string{named.Name, name})
					}
				}
			}
		}
		for _, raw := range ports {
			port := int(raw)
			if port < 1 || port > 65535 {
				continue
			}
			key := peer.GetPeerId() + "\x00" + hostname + "\x00" + ip.String() + "\x00" + strconv.Itoa(port)
			if route, ok := c.routes[key]; ok {
				wanted[key] = route
				if named {
					names[hostname] = route.address
				}
				continue
			}
			listener, assigned, err := nameClient.AcquireMachine(ctx, c.cfg.AccountID, peer.GetPeerId(), hostname, ip, port)
			if err != nil {
				if errors.Is(err, machineguard.ErrPortInUse) || errors.Is(err, machineguard.ErrListenerRefused) {
					// The guard's default deny remains in force without a lease. Another program's port or
					// another OS user's name or address refuses this one listener only: keep independent
					// routes and retry this port on reconciliation.
					conflictedPorts++
					if firstConflictedPort == 0 {
						firstConflictedPort = port
					}
					continue
				}
				c.resetNameGenerationLocked(ctx)
				return coordinatorOperationFailure("native_listener", err)
			}
			routeCtx, routeCancel := context.WithCancel(c.ctx)
			route := &guardedRoute{listener: listener, address: assigned, machineID: peer.GetPeerId(), port: port, ctx: routeCtx, cancel: routeCancel}
			wanted[key] = route
			if named {
				names[hostname] = assigned
			}
			c.routes[key] = route
			c.wg.Add(1)
			go c.serveRoute(route)
		}
	}
	serviceConflicts, err := c.acquireServicesLocked(ctx, nameClient, servicePeers, machineNames, wanted, names)
	if err != nil {
		c.resetNameGenerationLocked(ctx)
		return coordinatorOperationFailure("native_listener", err)
	}
	conflictedPorts += serviceConflicts
	_, localCertificates := nameClient.(interface {
		Certificate(context.Context, string) (machineguard.CertificateBundle, error)
	})
	if c.cfg.IssueCertificate != nil || localCertificates {
		c.addServiceBrowserRoutesLocked(servicePeers, machineNames, browserRoutes, &aliasSet)
	}
	// <name>.<domain> opens the named port unless a machine has that name: the machine wins.
	for _, named := range topLevel {
		host := named[0] + "." + c.localDomain()
		if _, exists := browserRoutes[host]; exists || c.machineAliases[named[0]] > 0 || named[0] == "gateway" {
			continue
		}
		if aliasSet.add(host, named[1]) {
			browserRoutes[host] = browserRoutes[named[1]]
		}
	}
	if detail := overLimitDetail(skippedMachines, skippedPorts, aliasSet.skipped); detail != c.overLimit {
		c.overLimit = detail
		if detail != "" {
			diagnosticlog.TryWarn("this account is above this computer's local access limits; the rest is served", "not_served", detail)
		}
	}
	if detail := sharedNamesDetail(machineNames.Shared); detail != c.sharedNames {
		c.sharedNames = detail
		if detail != "" {
			diagnosticlog.TryWarn("these machine names mean more than one machine and answer for neither", "names", detail)
		}
	}
	if conflictedPorts > 0 {
		diagnosticlog.TryInfo("protected machine ports remain blocked by local listener conflicts", "count", conflictedPorts, "first_port", firstConflictedPort)
	}
	c.browserPortsPending = false // set again below by every per-port listener that cannot start
	c.browserGatewayBusy, c.browserHTTPBusy, c.browserGatewayOwner = false, false, ""
	if len(browserRoutes) > 0 {
		web, err := c.prepareBrowserGatewayLocked(ctx, nameClient, browserRoutes, aliases)
		switch {
		case errors.Is(err, machineguard.ErrPortInUse), errors.Is(err, machineguard.ErrListenerRefused):
			// Another program (a web server on :443; :80 alone only sets browserHTTPBusy) owns a gateway port.
			// Machine names and native ports keep working; only browser URLs
			// are withdrawn, so a busy port must not degrade the whole daemon.
			c.browserGatewayBusy = true
			if machineguard.IsLowPortsRefused(err) {
				c.browserGatewayOwner = machineguard.LowPortsRefused
			} else {
				c.browserGatewayOwner = browserGatewayPortOwner()
			}
			diagnosticlog.TryWarn("browser gateway ports are not available; browser URLs are unavailable until they are", "owner", c.browserGatewayOwner)
			aliases = map[string]string{}
		case errors.Is(err, machineguard.ErrNamesRefused):
			// This OS user's browser names do not fit the guard: native access and machine names keep working.
			diagnosticlog.TryWarn("browser names were not published; machine access is unaffected", "error", err)
			aliases, aliasesRefused = map[string]string{}, true
		case browserCertificateFailure(err):
			// Browser trust (for example NSS certutil on Linux) is a prerequisite of browser URLs
			// only: native machine access and names keep working without them.
			c.observeBrowserTrustFailure(ctx, err)
			c.browserPending = true
			aliases = map[string]string{}
		case err != nil:
			c.resetNameGenerationLocked(ctx)
			var op coordinatorOperationError
			if !errors.As(err, &op) {
				err = coordinatorOperationFailure("browser_gateway", err)
			}
			return err
		default:
			c.browserPending = false
			wantedWeb[splitdns.BrowserGatewayHostname] = web
		}
	} else {
		c.browserPending = false
	}
	// The browser step above may have spent this stage's budget on browser trust; native access never pays for
	// that, so the policy and aliases are a stage of their own.
	ctx, cancelRest := c.stageCtx(c.cfg.ReconcileTimeout)
	defer cancelRest()
	// One policy transaction for every listener acquired above (one WFP Apply for N peers on Windows; Windows test machine
	// with ~20 peers timed out applying one per acquire). Until it lands the new addresses stay denied.
	if err := nameClient.ApplyPolicy(ctx); err != nil {
		c.resetNameGenerationLocked(ctx)
		return coordinatorOperationFailure("native_listener", err)
	}
	if err := nameClient.ReplaceAliases(ctx, aliases); errors.Is(err, machineguard.ErrNamesRefused) {
		aliasesRefused = true
	} else if err != nil {
		c.resetNameGenerationLocked(ctx)
		return coordinatorOperationFailure("browser_aliases", err)
	}
	if err := nameClient.ReplaceNames(ctx, names); err != nil && !errors.Is(err, machineguard.ErrNamesRefused) {
		c.resetNameGenerationLocked(ctx)
		return coordinatorOperationFailure("machine_names", err)
	} else {
		// The guard published every other name: a refused name degrades only that item (multi-account hosts);
		// it is retried and pb doctor names the step meanwhile.
		c.namesRefused = err != nil || aliasesRefused
		if err != nil {
			diagnosticlog.TryWarn("some machine names were not published; the others work", "error", err)
		}
	}
	var removedRoutes []*guardedRoute
	for key, route := range c.routes {
		if _, ok := wanted[key]; !ok {
			removedRoutes = append(removedRoutes, route)
		}
	}
	var removedWeb []guardedWebRoute
	for key, route := range c.webRoutes {
		if _, ok := wantedWeb[key]; !ok {
			removedWeb = append(removedWeb, route)
		}
	}
	cleanup := c.launchCleanupLocked(func() error {
		var causes []error
		// One policy change for all of them; each close below then finds its lease already gone. A change per
		// listener took 350 ms each at 1000 machines, so a few machines leaving outlasted the reconcile.
		if batch, ok := nameClient.(interface {
			ReleaseMachines(context.Context, []netip.AddrPort) error
		}); ok && len(removedRoutes) > 1 {
			var listeners []netip.AddrPort
			for _, route := range removedRoutes {
				listeners = append(listeners, netip.AddrPortFrom(route.address, uint16(route.port)))
			}
			causes = append(causes, lifecycleCleanup(batch.ReleaseMachines(ctx, listeners)))
		}
		for _, route := range removedRoutes {
			causes = append(causes, route.close())
		}
		for _, route := range removedWeb {
			causes = append(causes, lifecycleCleanup(route.proxy.Stop(ctx)))
		}
		return coordinatorFailure("removed local routes could not close", causes...)
	})
	select {
	case <-cleanup.done:
	case <-ctx.Done():
		c.resetNameGenerationLocked(ctx)
		return coordinatorOperationFailure("route_cleanup", errors.Join(ctx.Err(), context.Cause(ctx)))
	}

	c.routes = wanted
	c.webRoutes = wantedWeb
	return nil
}

// Claims are released only against the last complete inventory read (every machine, online or not), never
// against the routable peers: an offline machine keeps its address, and a withdrawal (expired services, a
// rejected snapshot, an outage) releases nothing. The guard holds released claims 7 days and refuses an
// empty set while claims exist.
func (c *Coordinator) replaceClaimsLocked(ctx context.Context, nameClient guardedNameClient) {
	if machines := c.claimMachines; c.cfg.AccountID != "" && len(machines) > 0 {
		if err := nameClient.ReplaceClaims(ctx, c.cfg.AccountID, machines); err != nil {
			diagnosticlog.TryWarn("local machine address claims were not updated; the guard keeps them", "error", err)
		}
	}
}

func (c *Coordinator) resetNameGenerationLocked(ctx context.Context) {
	client := c.nameClient
	c.nameClient = nil
	routes := c.routes
	webRoutes := c.webRoutes
	c.routes = make(map[string]*guardedRoute)
	c.webRoutes = make(map[string]guardedWebRoute)
	// A reset (guard, alias or name error) stops accepting but keeps established forwards: the next
	// successful reconcile cuts those of machines that are gone, and Stop cuts all.
	for _, route := range routes {
		route.markDraining()
		c.draining = append(c.draining, route)
	}
	cleanup := c.launchCleanupLocked(func() error {
		var causes []error
		// Close the old authority first; its releases cannot affect a replacement.
		if client != nil {
			causes = append(causes, lifecycleCleanup(client.Close()))
		}
		for _, route := range routes {
			causes = append(causes, route.stopAccepting())
		}
		for _, route := range webRoutes {
			causes = append(causes, lifecycleCleanup(route.proxy.Stop(ctx)))
		}
		return coordinatorFailure("local access generation could not close", causes...)
	})
	select {
	case <-cleanup.done:
	case <-ctx.Done():
	}

}

// cutWithdrawnDrainingLocked closes the draining routes the snapshot no longer authorizes (their machine and
// port, with the same rules that build the listeners) and those whose forwards have all ended.
func (c *Coordinator) cutWithdrawnDrainingLocked(ctx context.Context, peers []*daemonrpc.PeerUpdate) {
	if len(c.draining) == 0 {
		return
	}
	authorized := make(map[string]bool)
	for _, peer := range peers {
		if peer == nil || !peer.GetApproved() || !peer.GetOnline() || peer.GetAlias() == "" {
			continue
		}
		for _, port := range peer.GetExportedPorts() { // a machine without an address has none
			authorized[peer.GetPeerId()+"\x00"+strconv.Itoa(int(port))] = true
		}
		for _, service := range peer.GetServices() {
			authorized["service\x00"+peer.GetPeerId()+"\x00"+service.ID] = true
		}
	}
	var cut []*guardedRoute
	kept := c.draining[:0]
	for _, route := range c.draining {
		if route.idle() || !authorized[route.authorization()] {
			cut = append(cut, route)
		} else {
			kept = append(kept, route)
		}
	}
	c.draining = kept
	if len(cut) == 0 {
		return
	}
	cleanup := c.launchCleanupLocked(func() error {
		var causes []error
		for _, route := range cut {
			causes = append(causes, route.close())
		}
		return coordinatorFailure("withdrawn local forwards could not close", causes...)
	})
	select {
	case <-cleanup.done:
	case <-ctx.Done():
	}
}
