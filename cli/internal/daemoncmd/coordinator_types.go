package daemoncmd

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

// coordinatorFailure retains original independent causes without exposing peer
// names, addresses, transport text, or private payloads in presentation.
type coordinatorError struct {
	message string
	causes  []error
}

func (e coordinatorError) Error() string { return e.message }

func (e coordinatorError) Unwrap() []error { return e.causes }

func coordinatorFailure(message string, causes ...error) error {
	retained := make([]error, 0, len(causes))
	for _, cause := range causes {
		if cause != nil {
			retained = append(retained, cause)
		}
	}
	if len(retained) == 0 {
		return nil
	}
	return coordinatorError{message: message, causes: retained}
}

// shutdownCleanupFailure joins a component's cleanup failure into the daemon's result. A component that only reports
// the shutdown's own cancellation, once ctx is done, did what stopping asked of it: that is no failure to report.
func shutdownCleanupFailure(ctx context.Context, resultErr, cleanupErr error) error {
	if ctx.Err() != nil && canceledOnly(cleanupErr) {
		return resultErr
	}
	return coordinatorFailure("Paperboat daemon cleanup failed", resultErr, cleanupErr)
}

// canceledOnly reports whether err is context.Canceled, alone or under single wrappers (never a join with another failure).
func canceledOnly(err error) bool {
	for range 8 {
		if err == context.Canceled {
			return true
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapped.Unwrap()
	}
	return false
}

// Operation provenance survives joined cleanup failures without exposing the
// guard's response text, peer names, addresses, or certificate material.
type coordinatorOperationError struct {
	operation string
	cause     error
}

func (e coordinatorOperationError) Error() string { return "local machine access operation failed" }

func (e coordinatorOperationError) Unwrap() error { return e.cause }

func (e coordinatorOperationError) DiagnosticStage() string {
	switch e.operation {
	case "native_listener", "browser_http_listener", "browser_https_listener":
		return "listener_bind"
	case "browser_certificate":
		return "grant_issue"
	default:
		return "reconciliation"
	}
}

// LocalAccessStep names the failed local access step for pb doctor.
func (e coordinatorOperationError) LocalAccessStep() string { return e.operation }

func (e coordinatorOperationError) DiagnosticCode() string {
	return "local_access_" + e.operation + "_failed"
}

// localAccessReason is a local access failure this package detects itself. Its text is fixed (no peer name, address
// or guard text), so pb doctor shows it as the step's cause (localdaemon.LocalAccessCause).
type localAccessReason string

func (r localAccessReason) Error() string             { return string(r) }
func (r localAccessReason) LocalAccessReason() string { return string(r) }

// localAccessStepped names the step "reconcile" for a failure no step below named, so pb doctor never shows an
// unnamed step (a fresh Mac said only "a local access step failed (internal, errorString)").
func localAccessStepped(err error) error {
	var op coordinatorOperationError
	if err == nil || errors.As(err, &op) {
		return err
	}
	return coordinatorOperationFailure("reconcile", err)
}

func coordinatorOperationFailure(operation string, cause error) error {
	if cause == nil {
		return nil
	}
	return coordinatorOperationError{operation: operation, cause: cause}
}

type guardedNameClient interface {
	Acquire(context.Context, string, netip.Addr, int) (net.Listener, error)
	AcquireMachine(ctx context.Context, account, machine, hostname string, preferred netip.Addr, port int) (net.Listener, netip.Addr, error)
	AcquireMachineUDP(ctx context.Context, account, machine, hostname string, preferred netip.Addr, port int) (machineguard.PacketListener, netip.Addr, error)
	ApplyPolicy(context.Context) error
	ReplaceClaims(ctx context.Context, account string, machines []string) error
	ReplaceNames(context.Context, map[string]netip.Addr) error
	ReplaceAliases(context.Context, map[string]string) error
	ReplacePrivateDomains(context.Context, []string) error
	Status(context.Context) (machineguard.RuntimeStatus, error)
	Close() error
}

type CoordinatorConfig struct {
	// ObserveServices sees every inventory and service list before it is applied: the LAN route table and the exit rule
	// follow it at once, also when local names or listeners cannot be applied. True refreshes the inventory: the exit
	// nodes this account may use changed, and the menu bar app reads them from its snapshot.
	ObserveServices   func(machines []api.UserMachine, services []api.MachineServicesMachine, names daemonrpc.MachineNames, domain string) bool
	SocketAddress     string
	NameClient        guardedNameClient
	AccountID         string // the signed-in account this daemon serves; CLI requests must carry it
	AccountLabel      string
	ConnectNameClient func(context.Context) (guardedNameClient, error)
	DialMachine       func(context.Context, string, int) (net.Conn, error)
	// BlockedPort is why the server refuses a machine's port when an access rule closes it (tunnellease.BlockedPort).
	BlockedPort func(ctx context.Context, machineID string, port int) *lanroute.Refusal
	// DialService opens a stream to a port of a published LAN host service through its machine (lanroute.OpenService).
	DialService func(ctx context.Context, serviceID string, port uint16) (net.Conn, error)
	// OpenMachinePackets and OpenServicePackets are DialMachine and DialService for UDP ports.
	OpenMachinePackets func(ctx context.Context, machineID string, port int, handler udpflow.Handler) (udplink.Packets, error)
	OpenServicePackets func(ctx context.Context, serviceID string, port uint16, handler udpflow.Handler) (udplink.Packets, error)
	// LAN knows the names of machines that are offline, which the browser gateway answers itself; nil answers none.
	LAN *lanroute.Router
	// ServicesMoved learns which services are served at another address than the server's (lanroute.Router.SetMoved).
	ServicesMoved func(map[string]string)
	// ConsoleURL returns the console address from server discovery for the local access page; nil means none.
	ConsoleURL       func(context.Context) string
	ReconcileTimeout time.Duration
	// RetryBase and RetryMax bound the reconcile-retry backoff; zero means the package defaults.
	RetryBase            time.Duration
	RetryMax             time.Duration
	ReportReconcileError func(error)
	IssueCertificate     func(context.Context, string, string, int) (tls.Certificate, error)
}

type guardedRoute struct {
	listener  net.Listener                // nil for a UDP port
	packets   machineguard.PacketListener // nil for a TCP port
	address   netip.Addr                  // the local address the guard assigned to this machine for this user
	machineID string
	port      int
	serviceID string // a published LAN service's listener (coordinator_services.go)
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
	mu        sync.Mutex
	closing   bool
	draining  bool // stopped accepting; its forwards keep running until they end or the route is closed
	active    int  // forwards in flight
}

// stopAccepting closes only the listener: forwards already accepted keep running (a guard or name error
// must not cut a user's established connections; only withdrawal, revocation or Stop does, via close).
func (r *guardedRoute) stopAccepting() error {
	r.markDraining()
	return lifecycleCleanup(r.closeListener())
}

func (r *guardedRoute) closeListener() error {
	if r.packets != nil {
		return r.packets.Close()
	}
	return r.listener.Close()
}

// guardKey names this route's listener to the guard.
func (r *guardedRoute) guardKey() string {
	return machineguard.ListenerKey(r.address.String(), r.port, r.packets != nil)
}

// markDraining is set before the guard client closes: the guard then shuts the shared listening socket, and
// the accept loop must see an intentional stop, not a failed listener (which would cut the forwards).
func (r *guardedRoute) markDraining() {
	r.mu.Lock()
	r.draining = true
	r.mu.Unlock()
}

func (r *guardedRoute) isDraining() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.draining
}

// authorization is what a snapshot must still list for this route's forwards to keep running.
func (r *guardedRoute) authorization() string {
	if r.serviceID != "" {
		return "service\x00" + r.machineID + "\x00" + r.serviceID
	}
	return machineAuthorization(r.machineID, r.port, r.packets != nil)
}

func machineAuthorization(machineID string, port int, udp bool) string {
	return machineguard.ListenerKey(machineID, port, udp)
}

func (r *guardedRoute) idle() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active == 0
}

func (r *guardedRoute) finishForward() {
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	r.wg.Done()
}

func (r *guardedRoute) close() error {
	r.closeOnce.Do(func() {
		r.cancelNow()
		r.closeErr = lifecycleCleanup(r.closeListener())
		r.wg.Wait()
	})
	return r.closeErr
}

func (r *guardedRoute) cancelNow() {
	r.mu.Lock()
	if !r.closing {
		r.closing = true
		r.cancel()
	}
	r.mu.Unlock()
}

func (r *guardedRoute) startForward() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing {
		return false
	}
	r.wg.Add(1)
	r.active++
	return true
}

type guardedWebRoute struct {
	proxy         *splitdns.Proxy
	base          string
	browserRoutes map[string]splitdns.BrowserRoute
	state         *browserGatewayState
	ports         map[int]bool // machine ports with a per-port listener
}

// browserGatewayState is the running browser gateway's current routes, read by its certificate
// and revocation callbacks; a route change swaps it without restarting the gateway. Dials take the machine of the
// route the request matched (splitdns.MatchedRoute), not this state.
type browserGatewayState struct {
	mu     sync.RWMutex
	routes map[string]splitdns.BrowserRoute
	denied map[string]bool
}

func (s *browserGatewayState) set(routes map[string]splitdns.BrowserRoute, denied map[string]bool) {
	s.mu.Lock()
	s.routes, s.denied = routes, denied
	s.mu.Unlock()
}

func (s *browserGatewayState) get() (map[string]splitdns.BrowserRoute, map[string]bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.routes, s.denied
}

type limitedListener struct {
	net.Listener
	permits chan struct{}
	ctx     context.Context
}

func (l *limitedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.permits <- struct{}{}:
			return &limitedConn{Conn: conn, release: func() { <-l.permits }}, nil
		default:
			if err := lifecycleCleanup(conn.Close()); err != nil {
				errorreport.Current().ObserveFailure(l.ctx, "paperboat-daemon", "local_gateway", "delivery", "local_access_failed", err)
			}
		}
	}
}

type limitedConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

var errCoordinatorCleanupRunning = errors.New("previous local access cleanup is still running; wait for cleanup, then retry")

type generationCleanup struct {
	done chan struct{}
	err  error
}
