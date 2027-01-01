//go:build linux || darwin || windows

package machineguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

type controlConn interface {
	Identity() (string, error)
	Receive() (request, error)
	Send(response, net.Listener) error
	Close() error
}
type controlListener interface {
	Accept() (controlConn, error)
	Close() error
}
type reservations struct {
	Names  map[string]string `json:"names"`
	Claims map[string]claim  `json:"claims"`
}
type guardedLease struct {
	hostname, ip string
	port         int
	udp          bool // listener is a *udpSocket
	uid          string
	owner        controlConn // nil: inherited from the previous guard process, until its daemon re-acquires it
	listener     net.Listener
	storedName   int // bytes of its name in systemd's descriptor store; 0 when not stored
}
type guardServer struct {
	rulesApplied    bool // the rules were applied once: container mode no longer falls back
	rulesSkipped    bool // container mode applied no protection rules (no nft or CAP_NET_ADMIN)
	mu              sync.Mutex
	listenersMu     sync.Mutex // guards listing; "tcp_listeners" never runs under mu
	listing         map[uint32]bool
	listingSlot     chan struct{}
	cfg             Config
	reserved        reservations
	storedNames     int    // sum of the leases' storedName
	persisted       []byte // last reservations written; an unchanged state is not rewritten
	claims          *claimBook
	leases          map[string]*guardedLease
	gateways        map[int]*sharedGateway
	names           map[controlConn]map[string]string
	aliases         map[controlConn]map[string]string
	connections     map[controlConn]string
	departed        map[controlConn]chan struct{} // closed once the connection's leases are withdrawn
	wg              sync.WaitGroup
	closing         bool
	handingOver     bool // closing because paperboatd stops: preservable sockets stay for the next process (keeps)
	failures        chan error
	ca              *splitdns.CA
	publishCRL      func([]byte) error // nil where the platform has no system revocation store
	trustReady      bool
	certificateGate chan struct{}
	certificates    map[controlConn]map[string]cachedCertificate
	private         privateDomains
	leasePAC        []registeredPAC           // oldest first
	pacChanged      chan struct{}             // holds one: what a user is served changed (announceLeasePAC); nil on Windows
	switches        map[string]armedSwitch    // by uid; macOS only
	systemProxy     func(uid, address string) // set while the guard's proxy serves (SystemPAC): ends uid's connections to another proxy than address ("" is directly); macOS only
	sshSources      map[int]*sshSource        // managed SSH connections by their source port on 127.0.0.1 (macOS)
	// policyPending marks leases acquired since the last installed policy: an acquire only binds, and the
	// daemon's one "apply" per reconcile installs the policy of all of them in one transaction (one WFP Apply
	// for N peers, not N). Until then the new addresses stay denied (fail closed). One flag for the whole guard:
	// any connection's apply (or, where revocation needs the rules, release) installs every pending lease.
	policyPending bool
	// protectionProblem is why the installed policy is not the guard's (another program flushed it and the restore
	// failed); "" while it is in place. RuntimeStatus reports it.
	protectionProblem string
	trustMu           sync.Mutex // one CA/trust step at a time (start, pb trust)
}

// applyPolicy installs the whole access policy, policyIntact reports whether it is still installed as applied, and
// shutdownLease ends one listener; tests replace them.
var (
	applyPolicy   = applyProtection
	policyIntact  = protectionIntact
	shutdownLease = shutdownListener
)

// policyCheckInterval is how often the guard checks that no other program removed its policy (a VPN or firewall app
// reloading PF, `nft flush ruleset`): the check is a few reads, and a reload only follows a change.
var policyCheckInterval = 5 * time.Second

// errPolicyMissing is the failure reported once per occurrence through policyReport.
var errPolicyMissing = errors.New("machine guard protection rules were removed by another program")

var policyReport = errorreport.Streak{Operation: "access", Code: "local_access_failed"}

func Serve(ctx context.Context, cfg Config) (resultErr error) {
	if cfg.StateDir == "" {
		cfg.StateDir = stateDir()
	}
	activeCIDR := cfg.LoopbackCIDR
	if strings.TrimSpace(activeCIDR) == "" {
		activeCIDR = machineloopback.DefaultCIDR
	}
	prefix, err := machineloopback.Prefix(activeCIDR)
	if err != nil {
		return fmt.Errorf("machine loopback CIDR: %w", err)
	}
	if prefix.String() != machineloopback.DefaultCIDR {
		return errors.New("machine guard uses the fixed 127.100.0.0/16 range")
	}
	cfg.LoopbackCIDR = prefix.String()
	if err := requirePrivilege(); err != nil {
		return err
	}
	if cfg.Socket == "" {
		cfg.Socket = DefaultSocket()
	}
	if err := protectedDirectory(cfg.StateDir, 0700); err != nil {
		return err
	}
	lock, err := lockState(filepath.Join(cfg.StateDir, "lock"))
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, lock.Close()) }()
	g := &guardServer{cfg: cfg, publishCRL: platformPublishCRL, reserved: reservations{Names: map[string]string{}}, leases: map[string]*guardedLease{}, names: map[controlConn]map[string]string{}, connections: map[controlConn]string{}, failures: make(chan error, 1)}
	running.Store(g)
	defer running.CompareAndSwap(g, nil)
	if data, err := os.ReadFile(filepath.Join(cfg.StateDir, "reservations.json")); err == nil {
		if len(data) > maxJournal || json.Unmarshal(data, &g.reserved) != nil || g.reserved.Names == nil {
			return errors.New("invalid machine guard reservation journal")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if g.reserved.Claims == nil {
		g.reserved.Claims = map[string]claim{}
	}
	g.claims = &claimBook{Claims: g.reserved.Claims, bound: func(ip string) bool {
		for _, lease := range g.leases {
			if lease.ip == ip {
				return true
			}
		}
		return false
	}}
	if cfg.BrowserDomain != "" {
		if err := recordDefaultBrowserDomain(cfg.StateDir, cfg.BrowserDomain); err != nil {
			return fmt.Errorf("record the local access domain: %w", err)
		}
	}
	domains, err := loadBrowserDomains(cfg.StateDir)
	if err != nil {
		return err
	}
	g.private.held = domains.Private
	g.restoreInherited()
	defer retirePlatform(cfg)
	defer g.startLeasePAC(ctx)()
	if err = g.applyRules(ctx); err != nil {
		recordStartFailure(cfg.Socket, err)
		return err
	}
	clearStartFailure(cfg.Socket)
	// Default-deny rules intentionally survive process exit and are restored before
	// user sessions at boot.
	listener, err := listenControl(cfg.Socket)
	if err != nil {
		return err
	}
	defer func() {
		// Only paperboatd stopping (ctx ended: a restart or an update) hands the sockets to the next process; a guard
		// that failed inside a running paperboatd closes them, and the next guard binds its own.
		g.mu.Lock()
		g.handingOver = ctx.Err() != nil
		g.mu.Unlock()
		resultErr = errors.Join(resultErr, listener.Close(), g.closeOwned())
	}()
	if len(g.leases) > 0 {
		defer time.AfterFunc(leaseAdoptionWindow, g.releaseUnclaimed).Stop()
	}
	// Stopped before closeOwned (deferred earlier, so it runs later): no check re-applies rules a stop retires.
	watchCtx, stopWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(watchDone)
		g.watchPolicy(watchCtx)
	}()
	defer func() { stopWatch(); <-watchDone }()
	acceptErrors := make(chan error, 1)
	go func() {
		defer safego.Report()
		for {
			conn, err := listener.Accept()
			if err != nil {
				acceptErrors <- err
				return
			}
			g.mu.Lock()
			if len(g.connections) >= 128 {
				g.mu.Unlock()
				conn.Close()
				continue
			}
			g.connections[conn] = ""
			g.wg.Add(1)
			g.mu.Unlock()
			go g.serveConnection(ctx, conn)
		}
	}()
	// The local CA and its trust (key generation, update-ca-certificates, a macOS keychain prompt: up to
	// guardTrustTimeout) run after the socket is open, so a daemon connects at once and local machine names work
	// meanwhile; certificate requests fail until the CA is ready and RuntimeStatus reports TrustReady=false.
	caCtx, cancelCA := context.WithCancel(ctx)
	caDone := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(caDone)
		trustCtx, trustCancel := context.WithTimeout(caCtx, guardTrustTimeout)
		defer trustCancel()
		// Pending trust leaves the guard serving; RuntimeStatus reports TrustReady=false.
		if err := prepareGuardCA(g, trustCtx); err != nil && !isTrustPending(err) && caCtx.Err() == nil {
			g.fail(fmt.Errorf("prepare trusted local browser CA: %w", err))
		}
	}()
	defer func() { cancelCA(); <-caDone }()
	if err := NotifyReady(); err != nil {
		return err
	}
	return serveOutcome(ctx, acceptErrors, g.failures)
}

// serveOutcome is why Serve stopped. A real failure that is already there wins over a canceled ctx: the service log is the
// only place a stopped guard can say why, and "context canceled" must not replace it when both are ready.
func serveOutcome(ctx context.Context, acceptErrors, failures <-chan error) error {
	select {
	case err := <-acceptErrors:
		return err
	case err := <-failures:
		return err
	case <-ctx.Done():
		select {
		case err := <-acceptErrors:
			return err
		case err := <-failures:
			return err
		default:
			return ctx.Err()
		}
	}
}

// prepareGuardCA is the CA and trust step Serve runs once its socket is open; tests replace it.
var prepareGuardCA = (*guardServer).prepareLocalCA

// directBind is a container guard serving without protection rules (no nft or CAP_NET_ADMIN): with no nat
// redirect and no socket marks, every listener binds its own ip:port, unmarked. One guard runs per process.
var directBind atomic.Bool

// leaseAdoptionWindow is how long an inherited lease waits for its daemon to re-acquire it.
var leaseAdoptionWindow = time.Minute

// releaseUnclaimed closes the inherited leases no daemon re-acquired (the machine left, or its daemon is gone).
func (g *guardServer) releaseUnclaimed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return
	}
	var retired []net.Listener
	for key, lease := range g.leases {
		if lease.owner == nil {
			delete(g.leases, key)
			g.forget(lease)
			retired = append(retired, lease.listener)
		}
	}
	if len(retired) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := g.retireListeners(ctx, retired, true); err != nil {
			g.fail(err)
		}
	}
}

// retireListeners ends listeners already removed from g.leases and withdraws their rules. Where the rules match sockets
// by owner uid (macOS, closeAfterRules), the rules go first and the sockets close after, so no rule ever names a port
// whose guard socket is gone; elsewhere the sockets shut down first.
func (g *guardServer) retireListeners(ctx context.Context, listeners []net.Listener, apply bool) error {
	var err error
	shutdown := func() {
		for _, listener := range listeners {
			err = errors.Join(err, shutdownLease(listener))
		}
	}
	if !closeAfterRules {
		shutdown()
	}
	if apply {
		err = errors.Join(err, g.applyRules(ctx))
	}
	if closeAfterRules {
		shutdown()
	}
	return err
}

func (g *guardServer) closeOwned() error {
	g.mu.Lock()
	g.closing = true
	var closeErr error
	kept := map[string]*guardedLease{}
	var retired []net.Listener
	for key, lease := range g.leases {
		if g.keeps(lease) {
			// Left open and in the kernel's rules: the next guard process inherits the socket.
			kept[key] = lease
			continue
		}
		g.forget(lease) // out of systemd's descriptor store too
		retired = append(retired, lease.listener)
	}
	g.leases = kept
	for _, source := range g.sshSources { // their rules go with the leases'; their connections go on
		source.released, source.owner = true, nil
	}
	g.names = map[controlConn]map[string]string{}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	// With no lease left the rules are the fail-closed set (block lines only), loaded before the sockets close.
	closeErr = errors.Join(closeErr, g.retireListeners(shutdownCtx, retired, true))
	shutdownCancel()
	for conn := range g.connections {
		closeErr = errors.Join(closeErr, conn.Close())
	}
	g.mu.Unlock()
	g.wg.Wait()
	return closeErr
}
func (g *guardServer) serveConnection(ctx context.Context, conn controlConn) {
	defer safego.Report()
	defer g.wg.Done()
	defer conn.Close()
	uid, err := conn.Identity()
	if err != nil || usermode.Enabled() && uid != strconv.Itoa(os.Geteuid()) {
		return
	}
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.withdraw(ctx, conn)
		delete(g.connections, conn)
		if departed, ok := g.departed[conn]; ok {
			close(departed)
			delete(g.departed, conn)
		}
	}()

	g.mu.Lock()
	sameOwner := 0
	for other, owner := range g.connections {
		if other != conn && owner == uid {
			sameOwner++
		}
	}
	if sameOwner >= maxUserConnections {
		g.mu.Unlock()
		return
	}
	g.connections[conn] = uid
	if g.departed == nil {
		g.departed = map[controlConn]chan struct{}{}
	}
	g.departed[conn] = make(chan struct{})
	g.mu.Unlock()
	for {
		in, err := conn.Receive()
		if err != nil {
			return
		}
		opCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		var file net.Listener
		var status *RuntimeStatus
		var certificate *CertificateBundle
		var listeners []TCPListener
		if in.Operation == "tcp_listeners" {
			listeners, err = g.listTCP(opCtx, uid)
		} else if in.Operation == "status" {
			g.refreshPrivateDomains(ctx, uid)
			if runtime.GOOS == "darwin" {
				g.recheckTrust(opCtx)
			}
			status = g.runtimeStatus(uid)
		} else if in.Operation == "private_domains" {
			err = g.setPrivateDomains(ctx, uid, in.Domains)
		} else if in.Operation == "certificate" {
			certificate, err = g.certificate(opCtx, conn, uid, in.Hostname)
		} else {
			g.mu.Lock()
			in, err = g.assignClaim(uid, in)
			if err == nil {
				file, err = g.handle(opCtx, conn, uid, in)
			}
			if in.Operation == "aliases" || in.Operation == "release" || in.Operation == "release_all" { // nothing else withdraws a name
				g.pruneCertificates(conn, uid)
			}
			g.mu.Unlock()
		}
		cancel()
		out := response{Status: status, Certificate: certificate, TCPListeners: listeners}
		if in.Operation == "acquire" && err == nil {
			out.IP = in.IP
			_, out.Handoff = file.(handedOver)
		}
		if err != nil {
			out.Error, out.ErrorCode = err.Error(), errorCode(err)
		}
		if err := conn.Send(out, file); err != nil {
			return
		}

	}
}

// awaitDeparture waits, with g.mu released, until owner's leases are withdrawn; false if ctx ended first or owner is
// not a served connection.
func (g *guardServer) awaitDeparture(ctx context.Context, owner controlConn) bool {
	departed, ok := g.departed[owner]
	if !ok {
		return false
	}
	g.mu.Unlock()
	defer g.mu.Lock()
	select {
	case <-departed:
		return true
	case <-ctx.Done():
		return false
	}
}

// operationTimeout is below the client's exchangeTimeout, so a slow pfctl/ifconfig/nft run still answers in time.
const operationTimeout = 9 * time.Second

// errorCode types err for the client's responseError.
func errorCode(err error) string {
	switch {
	case errors.Is(err, ErrPortInUse):
		return "port_in_use"
	case IsLowPortsRefused(err):
		return "low_ports_refused"
	case errors.Is(err, ErrListenerRefused):
		return "listener_refused"
	case errors.Is(err, ErrNamesRefused):
		return "names_refused"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	}
	return ""
}

func (g *guardServer) runtimeStatus(uid string) *RuntimeStatus {
	private := g.private.states(uid)
	g.mu.Lock()
	defer g.mu.Unlock()
	renewal := g.ca != nil && !g.ca.ExpiresAt().After(time.Now().Add(localCARenewalWindow))
	domain, err := localBrowserDomain(g.cfg.StateDir)
	var root []byte
	if g.ca != nil {
		root = g.ca.CertPEM()
	}
	return &RuntimeStatus{RootCA: root, BrowserDomain: domain, PrivateDomains: private, RootRenewalRequired: renewal, TrustReady: g.trustReady && err == nil, Version: buildinfo.Version, Revision: Revision, LoopbackCIDR: g.cfg.LoopbackCIDR, Ready: true, Protection: g.protectionProblem, ActiveLeases: len(g.leases), Features: guardFeatures(), GatewayRefusals: gatewayRefusalSnapshot(), Refused: lastRefusedCaller(), StillDirect: mayBeDirect(uid), CABundle: userModeCABundle()}
}

// validName admits exactly one machine label beneath the owner's local access
// domain. The label "gateway" is reserved for the browser gateway.
func validName(host, domain string) bool {
	if domain == "" || len(host) > 253 || host != strings.ToLower(host) {
		return false
	}
	label, ok := strings.CutSuffix(host, "."+domain)
	return ok && label != "gateway" && splitdns.ValidBrowserLabel(label)
}

// validSubdomainName admits <port>.<machine>.<domain> with a canonical port.
func validSubdomainName(host, domain string) bool {
	port, machine, ok := strings.Cut(host, ".")
	number, err := strconv.Atoi(port)
	return ok && err == nil && number > 0 && number <= 65535 && port == strconv.Itoa(number) && validName(machine, domain)
}

func validProtectedBindAddress(address, cidr string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	number, _ := strconv.Atoi(port)
	// Port 0 is the guard's own free-port bind behind its redirect (portRedirects).
	return validAddressInCIDR(host, cidr) || validServiceAddressText(host) || host == splitdns.BrowserGatewayIP && (number == 0 || gatewayPortAllowed(number))
}

// gatewayPortAllowed is the set of ports the browser gateway address may serve: 80 and 443 for the web
// gateway and every other port for https://<machine>.<domain>:<port>. The guard is root and binds on behalf
// of the caller, so a port below 1024 needs no extra right; only the address is restricted.
func gatewayPortAllowed(port int) bool { return port >= 1 && port <= 65535 }

// protectedLoopbackCIDRs is the set of prefixes the guard denies by default and serves leases from: the one fixed
// machine range.
func protectedLoopbackCIDRs() []string { return []string{machineloopback.DefaultCIDR} }

func validAddressInCIDR(ip, cidr string) bool {
	if strings.TrimSpace(cidr) == "" {
		cidr = machineloopback.DefaultCIDR
	}
	if cidr != machineloopback.DefaultCIDR {
		return false
	}
	address, err := netip.ParseAddr(ip)
	prefix, prefixErr := machineloopback.Prefix(cidr)
	if err != nil || prefixErr != nil || !address.Is4() || !prefix.Contains(address) {
		return false
	}
	return machineloopback.MachineHost(address)
}

func (g *guardServer) handle(ctx context.Context, conn controlConn, uid string, in request) (net.Listener, error) {
	if in.Protocol != "" && in.Protocol != "udp" {
		return nil, errors.New("invalid protected listener protocol")
	}
	udp := in.Protocol == "udp"
	key := ListenerKey(in.IP, in.Port, udp)
	switch in.Operation {
	case "acquire":
		gateway := in.Hostname == splitdns.BrowserGatewayHostname && in.IP == splitdns.BrowserGatewayIP && gatewayPortAllowed(in.Port)
		if gateway && udp {
			return nil, errors.New("the browser gateway serves no UDP")
		}
		if gateway && gatewayRouting {
			return g.acquireGatewayRoute(ctx, conn, uid, in)
		}
		domain, err := localBrowserDomain(g.cfg.StateDir)
		if err != nil && !gateway {
			return nil, err
		}
		service := validServiceName(in.Hostname, domain) // a published LAN service: a /17 address, its browser alias may exist
		if !gateway && (!validLeaseName(in.Hostname, in.IP, domain, g.cfg.LoopbackCIDR) || in.Port < 1 || in.Port > 65535) {
			return nil, errors.New("invalid protected machine listener")
		}

		for other, aliases := range g.aliases {
			if _, exists := aliases[in.Hostname]; exists && !service && g.sameNamespace(other, uid) {
				return nil, errors.New("machine name conflicts with an active browser alias")
			}
		}
		if lease, exists := g.leases[key]; exists && lease.owner != nil && lease.owner != conn && lease.uid == uid &&
			g.awaitDeparture(ctx, lease.owner) {
			return g.handle(ctx, conn, uid, in) // the same user's reconnect raced its old connection's withdrawal
		}
		if lease, exists := g.leases[key]; exists {
			if lease.owner != nil || lease.uid != uid || lease.hostname != in.Hostname {
				return nil, listenerRefusal{reason: "protected listener is already owned by another connection"}
			}
			lease.owner = conn // the previous guard's socket, still bound and in the rules
			return lease.listener, nil
		}
		if err := g.reserveName(uid, in.Hostname); err != nil {
			return nil, err
		}
		bind := net.JoinHostPort(in.IP, strconv.Itoa(in.Port))
		if portRedirects && !directBind.Load() {
			bind = net.JoinHostPort(in.IP, "0") // the nat rule sends the lease's port here
		}
		listen := listenProtected
		if udp {
			listen = listenProtectedUDP
		}
		listener, err := listen(ctx, bind, g.cfg.LoopbackCIDR)
		if err != nil {
			return nil, fmt.Errorf("create protected listener: %w", err)
		}
		if usermode.Enabled() && !udp { // no firewall rule keeps others out: each caller is checked (UDP: AcquireMachineUDP)
			if listener, err = checkedListener(listener, uid, in.Port); err != nil {
				return nil, fmt.Errorf("create protected listener: %w", err)
			}
		}
		lease := &guardedLease{hostname: in.Hostname, ip: in.IP, port: in.Port, udp: udp, uid: uid, owner: conn, listener: listener}
		g.leases[key] = lease
		g.store(lease)
		g.policyPending = true
		return listener, nil
	case "apply":
		// The names and addresses of every acquire since the last apply become durable before they are reachable:
		// one write per reconcile, not one per listener.
		if err := g.persist(); err != nil {
			return nil, err
		}
		g.storeRest()
		return nil, g.ensurePolicy(ctx)
	case "release":
		if in.IP == splitdns.BrowserGatewayIP && gatewayRouting {
			key = gatewayRouteKey(key, uid)
		}
		lease, ok := g.leases[key]
		if !ok {
			return nil, nil
		}
		if lease.owner != conn {
			return nil, errors.New("protected listener belongs to another connection")
		}
		return nil, g.releaseLeases(ctx, conn, map[string]*guardedLease{key: lease})
	case "release_all":
		if len(in.Listeners) > maxUserListeners {
			return nil, errors.New("too many listeners")
		}
		owned := make(map[string]*guardedLease, len(in.Listeners))
		for _, key := range in.Listeners {
			if lease, ok := g.leases[key]; ok && lease.owner == conn { // another connection's, or already released: not ours
				owned[key] = lease
			}
		}
		return nil, g.releaseLeases(ctx, conn, owned)
	case "claims":
		if len(in.Machines) > maxClaimMachines {
			return nil, errors.New("too many machines")
		}
		present := make(map[string]bool, len(in.Machines))
		for _, machine := range in.Machines {
			present[machine] = true
		}
		if err := g.claims.releaseAbsent(uid, in.Account, present, time.Now()); err != nil {
			return nil, err
		}
		return nil, g.persist()
	case "aliases":
		return nil, g.replaceAliases(ctx, conn, uid, in.Names)
	case "ssh_source":
		return g.openSSHSource(ctx, conn, uid, in.IP, in.Port)
	case "ssh_source_release":
		return nil, g.releaseSSHSources(ctx, func(port int, source *sshSource) bool { return port == in.Port && source.owner == conn })
	case "tunnel_pac":
		if in.PAC != "" && !g.loginUser(uid) {
			return nil, errors.New("only the user Paperboat is installed for can set the browsers' exit node")
		}
		return nil, g.setLeasePAC(conn, in.PAC)
	case "switch":
		if runtime.GOOS == "darwin" || in.Self { // hostd read the PAC to register it: the programs read it here
			return nil, g.armSwitch(uid, in.Keep)
		}
		if len(in.Reader) != 2 || usermode.Enabled() {
			return nil, errors.New("invalid exit node switch")
		}
		return nil, EndDirect(uid, in.Reader[0], in.Reader[1], in.Keep)
	case "names":
		if len(in.Names) > MaxRoutedMachines+2*MaxRoutedServices { // a service can have a short name too
			return nil, errors.New("too many machine names")
		}
		domain, err := localBrowserDomain(g.cfg.StateDir)
		if err != nil && len(in.Names) > 0 {
			return nil, err
		}
		accepted := make(map[string]string, len(in.Names))
		var refused []string
		served := g.servedNames(conn)
	names:
		for name, ip := range in.Names {
			short := validName(name, domain) && validServiceAddressText(ip) // served decides whether it is a LAN host's
			if !short && !validLeaseName(name, ip, domain, g.cfg.LoopbackCIDR) && (!validSubdomainName(name, domain) || !validAddressInCIDR(ip, g.cfg.LoopbackCIDR)) {
				return nil, errors.New("invalid machine name")
			}
			if !served[[2]string{name, ip}] {
				refused = append(refused, name+" (no protected ready listener)")
				continue
			}
			// Publications are keyed by (uid, hostname): every OS user keeps the same short names and the routed
			// gateway sends each connection to its own user's daemon. Only another connection of the same user (or any
			// other connection where the gateway is not routed) clashes.
			for other, names := range g.names {
				if other == conn || (gatewayRouting && g.connections[other] != uid) {
					continue
				}
				if _, ok := names[name]; ok {
					refused = append(refused, name+" (already published by another connection of this user)")
					continue names
				}
			}
			accepted[name] = ip
		}
		if !maps.Equal(g.names[conn], accepted) {
			g.names[conn] = accepted
		}
		if len(refused) > 0 {
			slices.Sort(refused)
			if more := len(refused) - maxRefusedNamesListed; more > 0 {
				refused = append(refused[:maxRefusedNamesListed], fmt.Sprintf("and %d more", more))
			}
			return nil, namesRefusal{reason: "machine names not published: " + strings.Join(refused, ", ")}
		}
		return nil, nil
	default:
		return nil, errors.New("unknown machine guard operation")
	}
}
func has(m map[string]string, key string) bool { _, ok := m[key]; return ok }
func (g *guardServer) persist() error {
	data, err := json.Marshal(g.reserved)
	if err != nil {
		return err
	}
	// Every acquire persists under g.mu, and on slow storage an unchanged rewrite (two fsyncs) holds up all guard
	// requests past their deadline, so unchanged state is not rewritten.
	if bytes.Equal(data, g.persisted) {
		return nil
	}
	g.persisted = nil // a write that fails part-way leaves the file unknown
	//paperboat:allow-source-policy atomic-replacement owner=machineguard reason=inherited-acl-state-publication
	file, err := os.CreateTemp(g.cfg.StateDir, ".reservations-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0600); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	if err = replaceStateFile(name, filepath.Join(g.cfg.StateDir, "reservations.json")); err != nil {
		return err
	}
	if err = syncDirectory(g.cfg.StateDir); err != nil {
		return err
	}
	g.persisted = data
	return nil
}
func (g *guardServer) withdraw(ctx context.Context, conn controlConn) {
	var retired []net.Listener
	for key, lease := range g.leases {
		if lease.owner == conn {
			if g.closing && g.keeps(lease) {
				continue // the guard is being replaced: the socket outlives its connection
			}
			delete(g.leases, key)
			g.forget(lease)
			retired = append(retired, lease.listener)
		}
	}
	delete(g.names, conn)
	delete(g.aliases, conn)
	delete(g.certificates, conn)
	g.dropLeasePAC(conn)
	// If nft updates fail, retained kernel rules still demand the root-marked
	// listener; shutting down the shared listening socket disables every SCM_RIGHTS copy.
	// Existing unmarked replacement sockets still fail the retained SYN mark rule.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if len(retired) > 0 {
		if err := g.retireListeners(cleanupCtx, retired, !g.closing); err != nil {
			g.fail(err)
		}
	}
	_ = g.releaseSSHSources(cleanupCtx, func(_ int, source *sshSource) bool { return source.owner == conn })
}

// servedNames is every (hostname, address) conn holds a listener for. The browser gateway's own address is never a
// machine name's, so aliases do not appear here.
func (g *guardServer) servedNames(conn controlConn) map[[2]string]bool {
	served := make(map[[2]string]bool, len(g.leases))
	for _, lease := range g.leases {
		if lease.owner == conn {
			served[[2]string{lease.hostname, lease.ip}] = true
			served[[2]string{shortServiceName(lease.hostname, lease.ip), lease.ip}] = true
		}
	}
	return served
}

// releaseLeases withdraws conn's leases in one policy change.
func (g *guardServer) releaseLeases(ctx context.Context, conn controlConn, leases map[string]*guardedLease) error {
	if len(leases) == 0 {
		return nil
	}
	retired := make([]net.Listener, 0, len(leases))
	for key, lease := range leases {
		delete(g.leases, key)
		g.forget(lease)
		retired = append(retired, lease.listener)
	}
	g.removeUnservedNames(conn)
	if closeAfterRules {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := g.retireListeners(cleanupCtx, retired, true); err != nil {
			g.fail(err)
			return err
		}
		return nil
	}
	var shutdownErr error
	for _, listener := range retired {
		shutdownErr = errors.Join(shutdownErr, shutdownLease(listener))
	}
	if releaseDefersPolicy {
		if shutdownErr != nil {
			g.fail(shutdownErr)
			return shutdownErr
		}
		g.policyPending = true // the next apply, from any connection, retires the leases' rules
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := errors.Join(shutdownErr, g.applyRules(cleanupCtx)); err != nil {
		g.fail(err)
		return err
	}
	return nil
}

func (g *guardServer) removeUnservedNames(conn controlConn) bool {
	changed := false
	if len(g.names[conn]) == 0 {
		return false
	}
	served := g.servedNames(conn)
	for name, ip := range g.names[conn] {
		if !served[[2]string{name, ip}] {
			delete(g.names[conn], name)
			changed = true
		}
	}
	return changed
}

// store keeps a lease's socket for the next guard. One that cannot be kept serves all the same, and its daemon binds it
// again within seconds of a guard's replacement: a UDP one, which queues nothing, and those past maxStoredLeaseNames.
func (g *guardServer) store(lease *guardedLease) {
	if lease.udp || lease.storedName != 0 {
		return
	}
	if _, route := lease.listener.(*gatewayRoute); route {
		return // its gateway's shared socket is stored
	}
	if size := g.storedNameSize(lease); size > 0 && storeLease(lease) == nil {
		lease.storedName = size
		g.storedNames += size
	}
}

// storeRest tries again for the sockets that could not be stored when they were opened: the store failed, or had no room.
func (g *guardServer) storeRest() {
	for _, lease := range g.leases {
		g.store(lease)
	}
	for _, gateway := range g.gateways {
		gateway.store()
	}
}

// storedNameSize is what lease adds to the stored names, or 0 when it no longer fits.
func (g *guardServer) storedNameSize(lease *guardedLease) int {
	size := len(leaseFDName(lease)) + 1
	if g.storedNames+size > maxStoredLeaseNames {
		return 0
	}
	return size
}

// forget removes a withdrawn lease from systemd's descriptor store.
// keeps reports whether stopping the guard leaves this lease's socket to the next paperboatd. Registry lock held.
func (g *guardServer) keeps(lease *guardedLease) bool { return g.handingOver && preservable(lease) }

func (g *guardServer) forget(lease *guardedLease) {
	if lease.storedName == 0 {
		return
	}
	g.storedNames -= lease.storedName
	lease.storedName = 0
	forgetLease(lease)
}

func (g *guardServer) fail(err error) {
	select {
	case g.failures <- err:
	default:
	}
}

// watchPolicy puts the policy back within policyCheckInterval of another program removing it: the daemon's apply
// installs only new leases, so nothing else would until a lease changes.
func (g *guardServer) watchPolicy(ctx context.Context) {
	ticker := time.NewTicker(policyCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		checkCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		g.mu.Lock()
		// Persisted first, as the daemon's apply does: a pending lease is durable before it is reachable, and a release
		// deferred to "the next apply" (releaseDefersPolicy) is retired even if no daemon applies again.
		if !g.closing && g.rulesApplied && g.persist() == nil {
			_ = g.ensurePolicy(checkCtx)
		}
		g.mu.Unlock()
		cancel()
	}
}

// ensurePolicy installs the pending leases' policy, or, with none pending, checks that the installed policy is still
// the one applied and restores it when another program removed it. Registry lock held.
func (g *guardServer) ensurePolicy(ctx context.Context) error {
	if g.policyPending || g.rulesSkipped {
		return g.applyRules(ctx)
	}
	leases := g.sortedLeases()
	intact, checkErr := policyIntact(ctx, g.policyConfig(), leases)
	if checkErr == nil && intact {
		return nil
	}
	if g.protectionProblem == "" { // once per occurrence; a failing restore keeps it set until it succeeds
		slog.Warn("machine guard protection rules are missing; restoring them", "error", checkErr)
	}
	g.protectionProblem = "protection rules missing, restoring"
	policyReport.Fail(ctx, "machine_guard_firewall", errors.Join(errPolicyMissing, checkErr))
	if err := g.applyRules(ctx); err != nil {
		g.protectionProblem = "protection rules missing, restore failed: " + err.Error()
		policyReport.Fail(ctx, "machine_guard_firewall", err)
		return err
	}
	g.protectionProblem = ""
	slog.Info("machine guard protection rules restored")
	policyReport.Succeed(ctx)
	return nil
}

func (g *guardServer) sortedLeases() []*guardedLease {
	leases := make([]*guardedLease, 0, len(g.leases))
	for _, lease := range g.leases {
		leases = append(leases, lease)
	}
	sort.Slice(leases, func(i, j int) bool {
		if leases[i].ip != leases[j].ip {
			return leases[i].ip < leases[j].ip
		}
		if leases[i].port != leases[j].port {
			return leases[i].port < leases[j].port
		}
		return !leases[i].udp && leases[j].udp
	})
	return leases
}

// policyConfig is cfg with the rules this guard's managed SSH connections need now. Registry lock held.
func (g *guardServer) policyConfig() Config {
	cfg := g.cfg
	cfg.sshRules = g.sshRules()
	return cfg
}

func (g *guardServer) applyRules(ctx context.Context) error {
	leases := g.sortedLeases()
	if !g.rulesSkipped && usermode.Enabled() { // no root, no rules: checkedListener checks every caller instead
		g.rulesSkipped = true
		directBind.Store(true)
	}
	if g.rulesSkipped {
		return nil
	}
	if err := applyPolicy(ctx, g.policyConfig(), leases); err != nil {
		if !g.cfg.Container || g.rulesApplied {
			return err // a later failure with the table in the kernel is a real failure, never a fallback
		}
		// A container without nft or CAP_NET_ADMIN: its own network namespace is the boundary. Logged once.
		g.rulesSkipped = true
		directBind.Store(true)
		slog.Warn("machine guard protection rules skipped in container mode", "error", err)
	}
	g.policyPending = false
	g.rulesApplied = !g.rulesSkipped
	g.closeReleasedSSHSources()
	return nil
}

// assignClaim gives a machine listener request its address from the uid's claim for (account, machine): the
// preferred (server) address when it is free on this host, else another stable one. Registry lock held.
func (g *guardServer) assignClaim(uid string, in request) (request, error) {
	if in.Operation != "acquire" || in.Hostname == splitdns.BrowserGatewayHostname {
		return in, nil
	}
	preferred, err := netip.ParseAddr(in.IP)
	if err != nil {
		return in, errors.New("invalid preferred machine address")
	}
	if !validClaimField(in.Account) || !validClaimField(in.Machine) {
		return in, listenerRefusal{reason: "a machine address request needs a valid account and machine id"}
	}
	key := claimKey{UID: uid, Account: in.Account, Machine: in.Machine}
	ip, err := g.claims.assign(key, preferred, time.Now())
	if err != nil {
		return in, err
	}
	in.IP = ip
	return in, nil
}

func guardFeatures() []string {
	if gatewayRouting {
		return []string{FeatureAddressClaims, FeatureGatewayRouting}
	}
	return []string{FeatureAddressClaims}
}

func gatewayRouteKey(key, uid string) string { return key + "#" + uid }

// acquireGatewayRoute registers uid's daemon on a gateway port shared by every OS user. Called under g.mu.
func (g *guardServer) acquireGatewayRoute(ctx context.Context, conn controlConn, uid string, in request) (net.Listener, error) {
	if !in.Handoff {
		return nil, listenerRefusal{reason: "this machine guard routes the browser gateway by OS user; update pb for this user"}
	}
	key := gatewayRouteKey(net.JoinHostPort(in.IP, strconv.Itoa(in.Port)), uid)
	if _, exists := g.leases[key]; exists {
		return nil, listenerRefusal{reason: "protected listener is already owned by another connection"}
	}
	if g.listenersFull(uid) {
		return nil, listenerRefusal{reason: "machine guard reservation limit reached for this OS user"}
	}
	route, err := g.routeGateway(ctx, uid, in.Port)
	if err != nil {
		return nil, fmt.Errorf("create protected listener: %w", err)
	}
	g.leases[key] = &guardedLease{hostname: in.Hostname, ip: in.IP, port: in.Port, uid: uid, owner: conn, listener: route}
	g.policyPending = true
	return route, nil
}

// nameKey is the reservation key of a machine name or browser alias. Where the gateway is routed by uid a name belongs
// to one OS user's namespace only: two users may both have the same <machine>.<domain>, each reaching their own
// machine. Elsewhere a name is reserved for the whole host.
func nameKey(uid, hostname string) string {
	if gatewayRouting {
		return uid + ":" + hostname
	}
	return hostname
}

// sameNamespace reports whether names of conn's OS user can conflict with uid's names.
func (g *guardServer) sameNamespace(conn controlConn, uid string) bool {
	return !gatewayRouting || g.connections[conn] == uid
}

// listenersFull reports whether uid, or the whole host, holds all the listeners it may.
func (g *guardServer) listenersFull(uid string) bool {
	if len(g.leases) < maxUserListeners {
		return false
	}
	owned := 0
	for _, lease := range g.leases {
		if lease.uid == uid {
			owned++
		}
	}
	return owned >= maxUserListeners || len(g.leases) >= maxHostListeners
}

// reserveName reserves a machine name for uid, refusing a name another OS user holds in the same namespace and
// bounding how many names one user and the host keep.
func (g *guardServer) reserveName(uid, hostname string) error {
	key := nameKey(uid, hostname)
	atLimit := func() bool {
		return !has(g.reserved.Names, key) && (len(g.reserved.Names) >= maxHostNames || len(g.reserved.Names) >= maxUserNames && g.ownedNames(uid) >= maxUserNames)
	}
	if g.listenersFull(uid) {
		return listenerRefusal{reason: "machine guard reservation limit reached for this OS user"}
	}
	if atLimit() {
		g.pruneNames(uid)
		if atLimit() {
			return listenerRefusal{reason: "machine guard reservation limit reached for this OS user"}
		}
	}
	if owner, exists := g.reserved.Names[key]; exists && owner != uid {
		return listenerRefusal{reason: "machine name or address belongs to another OS user; choose a nonconflicting installation"}
	}
	g.reserved.Names[key] = uid
	return nil
}

// pruneNames forgets uid's reservations of names nothing serves any more (a machine that left the account), so a
// long-lived machine with peer churn never fills its per-user cap with dead names. Called at the cap, under g.mu.
func (g *guardServer) pruneNames(uid string) {
	live := map[string]bool{}
	for _, lease := range g.leases {
		if lease.uid == uid {
			live[lease.hostname] = true
		}
	}
	for conn, names := range g.names {
		if g.connections[conn] == uid {
			for name := range names {
				live[name] = true
			}
		}
	}
	for conn, aliases := range g.aliases {
		if g.connections[conn] == uid {
			for name := range aliases {
				live[name] = true
			}
		}
	}
	for key, owner := range g.reserved.Names {
		if owner == uid && !live[strings.TrimPrefix(key, uid+":")] {
			delete(g.reserved.Names, key)
		}
	}
}
