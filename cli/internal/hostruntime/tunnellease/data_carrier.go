package tunnellease

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	yamux "github.com/libp2p/go-yamux/v5"
	"github.com/quic-go/quic-go"
)

var (
	ErrDataCarrierLeaseInvalid      = errors.New("invalid temporary tunnel data-carrier attachment")
	ErrDataCarrierLeaseClosed       = errors.New("temporary tunnel data-carrier attachment is closed")
	ErrDataCarrierLeaseRoute        = errors.New("temporary tunnel data-carrier route is not admitted")
	ErrDataCarrierLeaseIdentity     = errors.New("temporary tunnel data-carrier identity mismatch")
	ErrDataCarrierLeaseOrigin       = errors.New("temporary tunnel data-carrier origin unavailable")
	ErrDataCarrierLeaseForward      = errors.New("temporary tunnel data-carrier stream forwarding failed")
	ErrDataCarrierLeaseHubClosed    = errors.New("temporary tunnel data-carrier hub is closed")
	ErrDataCarrierLeaseRegistration = errors.New("temporary tunnel data-carrier route is already registered")
)

// leaseStreamRejection exposes only finite diagnostic categories. Incoming
// metadata, resource identifiers and private origin values never enter errors.
type leaseStreamRejection struct{ cause string }

func (leaseStreamRejection) Error() string             { return "tunnel carrier stream rejected" }
func (leaseStreamRejection) DiagnosticStage() string   { return "stream_open" }
func (leaseStreamRejection) DiagnosticCode() string    { return "transport_failed" }
func (e leaseStreamRejection) DiagnosticCause() string { return e.cause }
func (leaseStreamRejection) DiagnosticErrno() int      { return 0 }

type leaseOriginConnectFailure struct{ cause error }

func (leaseOriginConnectFailure) Error() string           { return "tunnel origin connection failed" }
func (leaseOriginConnectFailure) DiagnosticStage() string { return "target_connect" }
func (leaseOriginConnectFailure) DiagnosticCode() string  { return "transport_failed" }
func (e leaseOriginConnectFailure) Unwrap() error         { return e.cause }

const (
	// One route can receive a burst as large as the carrier takes at once (F21-168: 1,000 simultaneous
	// connections lost ~1% to a queue of 16, closed silently).
	defaultDataCarrierLeaseQueue        = 1024
	defaultDataCarrierLeaseDialTimeout  = 10 * time.Second
	defaultDataCarrierLeaseCloseTimeout = 5 * time.Second
)

// LeaseOriginDialer owns the local origin connection policy. The default
// dialer handles the canonical TCP, Unix, and HTTPS target forms. A caller
// that needs a write-only CA or mTLS reference must inject the dialer; this
// package never accepts reusable credential bytes.
type LeaseOriginDialer func(context.Context, LeaseTarget) (io.ReadWriteCloser, error)

// DataCarrierLeaseHub is the single accept loop for one active carrier.
// Multiple foreground temporary tunnels must share a hub so an incoming stream cannot
// be consumed by the wrong temporary tunnel while another adapter is waiting.
type DataCarrierLeaseHub struct {
	active   *connector.ActiveDataCarrier
	identity connector.DataCarrierIdentity
	// edgeNodeID and edgeEpoch name the edge process at the other end, when known (the agent's
	// runtime carriers, PLAN 3a); private access grants bind to it.
	edgeNodeID, edgeEpoch string
	queue                 int
	observe               func(error)

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	closeOnce sync.Once
	mu        sync.Mutex
	closed    bool
	byRoute   map[string]*dataCarrierLeaseRegistration
	// lastStream is when the edge last opened a stream on this carrier (unix nanoseconds).
	lastStream atomic.Int64
}

type DataCarrierLeaseHubConfig struct {
	Active             *connector.ActiveDataCarrier
	Identity           connector.DataCarrierIdentity
	EdgeNodeID         string
	EdgeProcessEpoch   string
	QueueDepth         int
	ObserveStreamError func(error)
}

func NewDataCarrierLeaseHub(ctx context.Context, config DataCarrierLeaseHubConfig) (*DataCarrierLeaseHub, error) {
	if ctx == nil || config.Active == nil || config.Identity == (connector.DataCarrierIdentity{}) {
		return nil, ErrDataCarrierLeaseInvalid
	}
	if err := validateLeaseCarrierIdentity(config.Identity); err != nil {
		return nil, err
	}
	if config.QueueDepth == 0 {
		config.QueueDepth = defaultDataCarrierLeaseQueue
	}
	if config.QueueDepth < 1 || config.QueueDepth > 1024 {
		return nil, ErrDataCarrierLeaseInvalid
	}
	hubContext, cancel := context.WithCancel(ctx)
	hub := &DataCarrierLeaseHub{active: config.Active, identity: config.Identity, edgeNodeID: config.EdgeNodeID, edgeEpoch: config.EdgeProcessEpoch, queue: config.QueueDepth, observe: config.ObserveStreamError, ctx: hubContext, cancel: cancel, done: make(chan struct{}), byRoute: make(map[string]*dataCarrierLeaseRegistration)}
	// Start exactly one accept loop at construction. This makes Close safe even
	// when a caller has not registered a temporary tunnel yet and keeps ownership of
	// ActiveDataCarrier.AcceptStream centralized from the first stream onward.
	go hub.acceptLoop()
	return hub, nil
}

// Register reserves one exact tunnel route. The registration owns only its
// bounded stream queue; the hub continues serving other routes when it is
// closed.
func (h *DataCarrierLeaseHub) Register(routeID string) (*DataCarrierLeaseRegistration, error) {
	if h == nil || connectorprotocol.ValidateIdentifier(routeID) != nil {
		return nil, ErrDataCarrierLeaseInvalid
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ErrDataCarrierLeaseHubClosed
	}
	if _, exists := h.byRoute[routeID]; exists {
		h.mu.Unlock()
		return nil, ErrDataCarrierLeaseRegistration
	}
	registration := &dataCarrierLeaseRegistration{hub: h, routeID: routeID, queue: make(chan *dataCarrierLeaseStream, h.queue), done: make(chan struct{})}
	h.byRoute[routeID] = registration
	h.mu.Unlock()
	h.active.LogEvent(connector.CarrierEvent{Event: "route_attach", Route: routeID})
	return &DataCarrierLeaseRegistration{registration: registration}, nil
}

// DataCarrierLeaseRegistration is the route-scoped receive boundary used by
// DataCarrierLeaseCarrier. It exposes no carrier-wide accept operation.
type DataCarrierLeaseRegistration struct {
	registration *dataCarrierLeaseRegistration
	closeOnce    sync.Once
}

func (r *DataCarrierLeaseRegistration) Accept(ctx context.Context) (*connector.DataCarrierStream, connector.StreamOpen, error) {
	if r == nil || r.registration == nil || ctx == nil {
		return nil, connector.StreamOpen{}, ErrDataCarrierLeaseInvalid
	}
	select {
	case accepted := <-r.registration.queue:
		if accepted.stream == nil {
			return nil, connector.StreamOpen{}, accepted.err
		}
		return accepted.stream, accepted.open, nil
	case <-r.registration.done:
		return nil, connector.StreamOpen{}, r.registration.err()
	case <-ctx.Done():
		return nil, connector.StreamOpen{}, ctx.Err()
	}
}

// AcceptStream is Accept, so a registration can feed an origin forwarder.
func (r *DataCarrierLeaseRegistration) AcceptStream(ctx context.Context) (*connector.DataCarrierStream, connector.StreamOpen, error) {
	return r.Accept(ctx)
}

func (r *DataCarrierLeaseRegistration) Close() error {
	if r == nil || r.registration == nil {
		return nil
	}
	r.closeOnce.Do(func() { r.registration.close() })
	return nil
}

func (h *DataCarrierLeaseHub) Identity() connector.DataCarrierIdentity {
	if h == nil {
		return connector.DataCarrierIdentity{}
	}
	return h.identity
}

// Edge names the edge process at the other end of the carrier, when known.
func (h *DataCarrierLeaseHub) Edge() (nodeID, processEpoch string) {
	if h == nil {
		return "", ""
	}
	return h.edgeNodeID, h.edgeEpoch
}

// Carrier is the active carrier the hub routes; nil for a nil hub.
func (h *DataCarrierLeaseHub) Carrier() *connector.ActiveDataCarrier {
	if h == nil {
		return nil
	}
	return h.active
}

// LastStream is when the edge last opened a stream on this carrier; zero before the first.
func (h *DataCarrierLeaseHub) LastStream() time.Time {
	if nanos := h.lastStream.Load(); nanos != 0 {
		return time.Unix(0, nanos)
	}
	return time.Time{}
}

func (h *DataCarrierLeaseHub) Done() <-chan struct{} {
	if h == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return h.done
}

// Close stops the one hub accept loop and releases queued streams. It does
// not close the active carrier because tunnel-manager remains its owner.
func (h *DataCarrierLeaseHub) Close() error {
	if h == nil {
		return nil
	}
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closed = true
		registrations := make([]*dataCarrierLeaseRegistration, 0, len(h.byRoute))
		for _, registration := range h.byRoute {
			registrations = append(registrations, registration)
		}
		h.byRoute = make(map[string]*dataCarrierLeaseRegistration)
		h.mu.Unlock()
		h.cancel()
		for _, registration := range registrations {
			registration.closeWith(ErrDataCarrierLeaseHubClosed)
		}
		<-h.done
	})
	return nil
}

type dataCarrierLeaseRegistration struct {
	hub     *DataCarrierLeaseHub
	routeID string
	queue   chan *dataCarrierLeaseStream // pointers: a deep queue per route stays 8 bytes a slot
	done    chan struct{}

	mu        sync.Mutex
	closed    bool
	errValue  error
	closeOnce sync.Once
}

type dataCarrierLeaseStream struct {
	stream *connector.DataCarrierStream
	open   connector.StreamOpen
	err    error
}

func (r *dataCarrierLeaseRegistration) err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.errValue != nil {
		return r.errValue
	}
	return ErrDataCarrierLeaseClosed
}

func (r *dataCarrierLeaseRegistration) close() {
	r.closeWith(ErrDataCarrierLeaseClosed)
	if r.hub != nil {
		r.hub.mu.Lock()
		current := r.hub.byRoute[r.routeID] == r
		if current {
			delete(r.hub.byRoute, r.routeID)
		}
		r.hub.mu.Unlock()
		if current {
			r.hub.active.LogEvent(connector.CarrierEvent{Event: "route_detach", Route: r.routeID, Reason: "route_closed"})
		}
	}
}

func (r *dataCarrierLeaseRegistration) closeWith(err error) {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.errValue = err
		for {
			select {
			case accepted := <-r.queue:
				if accepted.stream != nil {
					_ = accepted.stream.Close()
				}
			default:
				close(r.done)
				r.mu.Unlock()
				return
			}
		}
	})
}

func (r *dataCarrierLeaseRegistration) enqueue(accepted dataCarrierLeaseStream) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	select {
	case r.queue <- &accepted:
		return true
	default:
		return false
	}
}

func (h *DataCarrierLeaseHub) acceptLoop() {
	defer close(h.done)
	for {
		stream, open, err := h.active.AcceptStream(h.ctx)
		if err != nil {
			if h.ctx.Err() != nil {
				h.mu.Lock()
				h.closed = true
				h.mu.Unlock()
				h.closeRegistrations(ErrDataCarrierLeaseHubClosed)
				return
			}
			h.mu.Lock()
			h.closed = true
			h.mu.Unlock()
			h.closeRegistrations(errors.Join(ErrDataCarrierLeaseHubClosed, err))
			return
		}
		if stream == nil {
			continue
		}
		h.lastStream.Store(time.Now().UnixNano())
		if open == (connector.StreamOpen{}) {
			open, err = connectorprotocol.ReadStreamOpen(stream)
		} else {
			err = open.Validate()
		}
		if err != nil {
			h.rejectStream(stream, "invalid_request")
			continue
		}
		if !leaseIdentityMatches(h.identity, open) {
			h.rejectStream(stream, "permission_denied")
			continue
		}
		if open.Kind == connectorprotocol.Goaway {
			// The edge is draining this carrier; the pool replaces it (no route owns the notice).
			go stream.HandleGoaway()
			continue
		}
		h.mu.Lock()
		registration := h.byRoute[open.RouteID]
		h.mu.Unlock()
		if registration == nil {
			h.rejectStream(stream, "not_found")
			continue
		}
		if !registration.enqueue(dataCarrierLeaseStream{stream: stream, open: open}) {
			h.rejectStream(stream, "resource_exhausted")
		}
	}
}

func (h *DataCarrierLeaseHub) rejectStream(stream io.Closer, cause string) {
	_ = stream.Close()
	if h.observe != nil {
		h.observe(leaseStreamRejection{cause: cause})
	}
}

func (h *DataCarrierLeaseHub) closeRegistrations(err error) {
	h.mu.Lock()
	registrations := make([]*dataCarrierLeaseRegistration, 0, len(h.byRoute))
	for _, registration := range h.byRoute {
		registrations = append(registrations, registration)
	}
	h.byRoute = make(map[string]*dataCarrierLeaseRegistration)
	h.mu.Unlock()
	for _, registration := range registrations {
		registration.closeWith(err)
	}
}

// DataCarrierLeaseCarrier adapts one route registration to leased.Carrier.
// It probes the local origin before reporting readiness and then forwards
// admitted streams without buffering application bytes.
//
// Inspector and Registry thread the daemon's one shared capture store and
// replay bindings through ephemeral browser forwarding. Both are optional:
// nil keeps the exact previous behavior. When set, stopping the lease's
// carrier unregisters replay; revocation/purge additionally follows an ended
// lease (canceled context, passed deadline or closed carrier) while transient
// forwarding errors keep retained records for the retry.
type DataCarrierLeaseCarrier struct {
	hub                    *DataCarrierLeaseHub
	active                 *connector.ActiveDataCarrier
	identity               connector.DataCarrierIdentity
	routeID                string
	dialer                 LeaseOriginDialer
	browserIngress         tunnelmanager.IngressAuthorityFunc
	browserRouteGeneration uint64
	inspector              *inspector.Store
	registry               *inspector.Registry
	inspectorHTTP          tunnelmanager.AuthenticatedInspectorHTTP
	dialWait               time.Duration
	closeWait              time.Duration
	observe                func(error)
	ownHub                 bool
	originProbeInterval    time.Duration
	inboxPath              func() (string, error)
	health                 *originhealth.Tracker
	// currentLease is the lease as last renewed; nil serves the lease Run was given.
	currentLease func() Lease

	mu        sync.Mutex
	closed    bool
	register  *DataCarrierLeaseRegistration
	runCancel context.CancelFunc
	runDone   chan struct{}
}

type DataCarrierLeaseCarrierConfig struct {
	Hub      *DataCarrierLeaseHub
	Active   *connector.ActiveDataCarrier
	Identity connector.DataCarrierIdentity
	// RouteID is the server-authorized route admission key. It may differ
	// from the tunnel lease ID when a temporary tunnel is attached to an ephemeral
	// route. An empty value keeps the direct carrier constructor compatible
	// with leases whose route and lease IDs are identical.
	RouteID                string
	DialOrigin             LeaseOriginDialer
	BrowserIngress         tunnelmanager.IngressAuthorityFunc
	BrowserRouteGeneration uint64
	// Inspector and Registry are the daemon's shared capture store and
	// replay bindings. Nil disables ephemeral HTTP capture/replay.
	Inspector          *inspector.Store
	Registry           *inspector.Registry
	InspectorHTTP      tunnelmanager.AuthenticatedInspectorHTTP
	OriginDialTimeout  time.Duration
	OriginCloseTimeout time.Duration
	ObserveStreamError func(error)
	// OriginProbeInterval is how often the app is probed while the temporary tunnel runs; zero selects
	// originhealth.DefaultProbeInterval.
	OriginProbeInterval time.Duration
	// InboxPath is the machine's Inbox folder, the home of "file" tunnel targets.
	InboxPath func() (string, error)
}

func NewDataCarrierLeaseCarrier(config DataCarrierLeaseCarrierConfig) (*DataCarrierLeaseCarrier, error) {
	if config.Hub == nil && config.Active == nil || config.Hub != nil && config.Active != nil {
		return nil, ErrDataCarrierLeaseInvalid
	}
	ownHub := false
	if config.Hub == nil {
		if config.Identity == (connector.DataCarrierIdentity{}) {
			return nil, ErrDataCarrierLeaseInvalid
		}
		var err error
		config.Hub, err = NewDataCarrierLeaseHub(context.Background(), DataCarrierLeaseHubConfig{Active: config.Active, Identity: config.Identity})
		if err != nil {
			return nil, err
		}
		ownHub = true
	}
	if config.Identity == (connector.DataCarrierIdentity{}) {
		config.Identity = config.Hub.Identity()
	}
	if err := validateLeaseCarrierIdentity(config.Identity); err != nil || config.Hub.Identity() != config.Identity {
		return nil, ErrDataCarrierLeaseIdentity
	}
	if config.RouteID != "" && connectorprotocol.ValidateIdentifier(config.RouteID) != nil {
		return nil, ErrDataCarrierLeaseInvalid
	}
	if config.OriginDialTimeout == 0 {
		config.OriginDialTimeout = defaultDataCarrierLeaseDialTimeout
	}
	if config.OriginCloseTimeout == 0 {
		config.OriginCloseTimeout = defaultDataCarrierLeaseCloseTimeout
	}
	if config.OriginDialTimeout <= 0 || config.OriginCloseTimeout <= 0 {
		return nil, ErrDataCarrierLeaseInvalid
	}
	return &DataCarrierLeaseCarrier{hub: config.Hub, active: config.Active, identity: config.Identity, routeID: config.RouteID, dialer: config.DialOrigin, browserIngress: config.BrowserIngress, browserRouteGeneration: config.BrowserRouteGeneration, inspector: config.Inspector, registry: config.Registry, inspectorHTTP: config.InspectorHTTP, dialWait: config.OriginDialTimeout, closeWait: config.OriginCloseTimeout, observe: config.ObserveStreamError, ownHub: ownHub, originProbeInterval: config.OriginProbeInterval, inboxPath: config.InboxPath}, nil
}

func (c *DataCarrierLeaseCarrier) Run(ctx context.Context, lease Lease, ready func(Lease) error) error {
	if c == nil || ctx == nil || ready == nil {
		return ErrDataCarrierLeaseInvalid
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrDataCarrierLeaseClosed
	}
	if c.register != nil {
		c.mu.Unlock()
		return ErrDataCarrierLeaseInvalid
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	routeID := c.routeID
	if routeID == "" {
		routeID = lease.ID
	}
	if connectorprotocol.ValidateIdentifier(routeID) != nil {
		cancelRun()
		c.mu.Unlock()
		return ErrDataCarrierLeaseInvalid
	}
	registration, err := c.hub.Register(routeID)
	if err != nil {
		cancelRun()
		c.mu.Unlock()
		return err
	}
	c.register = registration
	c.runCancel = cancelRun
	c.runDone = runDone
	c.mu.Unlock()
	defer func() {
		_ = registration.Close()
		cancelRun()
		close(runDone)
		c.mu.Lock()
		if c.register == registration {
			c.register = nil
		}
		if c.runDone == runDone {
			c.runDone = nil
			c.runCancel = nil
		}
		registry, store := c.registry, c.inspector
		c.mu.Unlock()
		// The lease no longer has an active target: deliberate replay must
		// stop immediately. Captures are kept under the tunnel's own route, which
		// a tunnel made lasting serves on, so they stay then. Retained captures are
		// additionally purged when the lease itself ended (canceled owner
		// context, passed deadline or closed carrier); transient forwarding
		// errors keep them for the retry instead of forcing the owner to
		// re-enable capture.
		route := tunnelv1.DefaultRouteID(lease.ID)
		lasting := c.currentLease != nil && c.currentLease().Permanent
		if registry != nil && !lasting {
			registry.Unregister(route)
		}
		if store != nil && !lasting && (ctx.Err() != nil || !serverclock.Now().UTC().Before(lease.LeaseDeadline) || c.isClosed()) {
			// The in-memory revoke is immediate; a failed policy-file rewrite only leaves a stale entry for restart.
			if err := store.Revoke(route); err != nil {
				slog.Warn("inspector policy file was not rewritten after revoke", "tunnel", lease.ID, "error", err)
			}
		}
	}()

	dialWait := c.dialWait
	if lease.LazyLifecycle != nil && dialWait > LazyOriginConnectTimeout {
		dialWait = LazyOriginConnectTimeout
	}
	probeCtx, cancelProbe := context.WithTimeout(runCtx, dialWait)
	if lease.LazyLifecycle != nil {
		err = c.probeLazyHTTP(probeCtx, lease)
	} else {
		var origin io.ReadWriteCloser
		origin, err = c.dialOrigin(probeCtx, withPublicHost(lease.Target, lease.Endpoint))
		if origin != nil {
			_ = closeWithTimeout(origin, c.closeWait)
		}
	}
	cancelProbe()
	if err != nil && lease.LazyLifecycle != nil {
		return errors.Join(ErrDataCarrierLeaseOrigin, err)
	}
	// An app that is not running yet does not hold the address back, as ngrok and cloudflared
	// publish a tunnel before its origin answers: the temporary tunnel goes ready and reports the origin
	// down at once, and the origin health probe reports it up when the app starts. Waiting for the
	// app left a temporary tunnel started from the console at "Starting" with no reason (prod 2026-11-10).
	originDown := err
	observed := lease
	observed.State, observed.AllocationState, observed.EdgeState, observed.OriginState = "ready", "ready", "ready", "ready"
	// The route is registered and its origin answers: serve the edge's streams now and report
	// readiness alongside, as cloudflared and ngrok serve a tunnel the moment it is registered.
	// Serving waited for the report before, so every stream the edge sent while the server still
	// answered "not served" queued unanswered (prod 2026-10-26: 1 in 4 temporary tunnels never loaded).
	// A readiness failure that is not transient ends the route.
	var readyFailure atomic.Pointer[error]
	go func() {
		if err := ready(observed); err != nil {
			readyFailure.Store(&err)
			cancelRun()
			return
		}
		if originDown != nil {
			leaseOriginReports.report(lease.ID, originhealth.Event{Key: "origin", State: originhealth.Down, Reason: originhealth.Classify(originDown), At: time.Now()})
		}
		c.startOriginHealth(runCtx, lease)
		// Publish the lease's replay binding once the target is ready, so public
		// HTTP (which carries no per-stream decision) replays against current
		// lease authority. Browser streams use the same lease identity.
		if identity := leaseCaptureIdentity(lease, c.browserRouteGeneration); identity != nil && c.registry != nil && c.inspector != nil && isLeaseHTTPScheme(lease.Target.Scheme) {
			target := lease.Target
			dialWait := c.dialWait
			if lease.LazyLifecycle != nil && dialWait > LazyOriginConnectTimeout {
				dialWait = LazyOriginConnectTimeout
			}
			verification := "not_applicable"
			if target.Scheme == "https" {
				verification = "system"
			}
			c.registerReplay(c.leaseHTTPRoute(lease.ID, target, verification, dialWait), target, identity)
		}
	}()

	inspectorPermits := make(chan struct{}, 4)
	var streams sync.WaitGroup
	for {
		stream, open, err := registration.Accept(runCtx)
		if err != nil {
			streams.Wait()
			if failure := readyFailure.Load(); failure != nil && ctx.Err() == nil {
				return *failure
			}
			if ctx.Err() != nil || c.isClosed() {
				return nil
			}
			if errors.Is(err, ErrDataCarrierLeaseHubClosed) || errors.Is(err, connector.ErrDataCarrierClosed) {
				return &RetryableCarrierError{Err: err}
			}
			return err
		}
		if open.RouteID != routeID || !leaseIdentityMatches(c.identity, open) {
			_ = stream.Close()
			if c.observe != nil {
				c.observe(leaseStreamRejection{cause: "permission_denied"})
			}
			continue
		}
		if open.Kind == connectorprotocol.InspectorHTTP {
			if c.inspectorHTTP == nil {
				_ = stream.Close()
				continue
			}
			select {
			case inspectorPermits <- struct{}{}:
				streams.Add(1)
				go func(stream *connector.DataCarrierStream, open connectorprotocol.StreamOpen) {
					defer safego.Report()
					defer streams.Done()
					defer func() { <-inspectorPermits }()
					defer stream.Close()
					err := tunnelmanager.ServeInspectorStream(supportref.WithContext(runCtx, open.SupportReference), stream, open, c.inspectorHTTP)
					if err != nil && c.observe != nil {
						c.observe(supportref.WrapError(err, open.SupportReference))
					}
				}(stream, open)
			default:
				_ = stream.Close()
			}
			continue
		}
		mode := lease.AccessMode
		if c.currentLease != nil {
			mode = c.currentLease().AccessMode
		}
		if mode == "team" && open.Kind != "http_browser" {
			_ = stream.Close()
			if c.observe != nil {
				c.observe(fmt.Errorf("%w: a team temporary tunnel takes only signed-in browser streams, got %q", connectorprotocol.ErrIngressDenied, open.Kind))
			}
			continue
		}
		streams.Add(1)
		go func(stream *connector.DataCarrierStream) {
			defer safego.Report()
			defer streams.Done()
			streamCtx := runCtx
			streamDone := func() {}
			if lease.LazyLifecycle != nil {
				deadline := time.Time{}
				if open.Kind == "http_browser" {
					// Browser ingress revalidates and enforces its own shorter
					// authorization deadline inside forwardBrowser.
					deadline = lease.LeaseDeadline
				}
				streamCtx, streamDone = lease.LazyLifecycle.BeginStream(runCtx, deadline)
			}
			defer streamDone()
			// The edge's reference for this visitor request: every line and report about this stream carries it.
			streamCtx = supportref.WithContext(streamCtx, open.SupportReference)
			var err error
			if open.Kind == "http_browser" {
				err = c.forwardBrowser(streamCtx, stream, open, lease)
			} else {
				err = c.forward(streamCtx, stream, lease.Target, lease.LazyLifecycle != nil, lease)
			}
			if err != nil && c.observe != nil {
				c.observe(supportref.WrapError(err, open.SupportReference))
			}
		}(stream)
	}
}

func (c *DataCarrierLeaseCarrier) probeLazyHTTP(ctx context.Context, lease Lease) error {
	verification := "not_applicable"
	if lease.Target.Scheme == "https" {
		verification = "system"
	}
	route := hoststate.TunnelConfigRoute{ID: c.routeID, Protocol: "http", OriginScheme: lease.Target.Scheme, OriginAddress: lease.Target.Address, TLSVerification: verification, PreserveHost: false, ConnectTimeoutMs: int32(LazyOriginConnectTimeout / time.Millisecond), IdleTimeoutMs: 1000, DesiredState: "active"}
	if lease.Target.HostHeader != "" { // probe with the Host the app will be sent
		route.HostOverride = &lease.Target.HostHeader
	}
	// The probe request names a placeholder host, so the TLS name is set here.
	if name := withPublicHost(lease.Target, lease.Endpoint).PublicHost; name != "" && route.OriginScheme == "https" && connectorprotocol.OriginHostIsLocalhostOrIP(route.OriginAddress) {
		route.TLSServerName = &name
	}
	transport := &tunnelmanager.OriginHTTPTransport{}
	if c.dialer != nil {
		transport.Dialer = leaseBrowserDialer{carrier: c, target: lease.Target}
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, "http://paperboat-origin.invalid/", nil)
	if err != nil {
		return err
	}
	response, err := transport.RoundTrip(ctx, route, request)
	if err != nil {
		return err
	}
	if response.Body != nil {
		_ = response.Body.Close()
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusInternalServerError {
		return ErrDataCarrierLeaseOrigin
	}
	return nil
}

func (c *DataCarrierLeaseCarrier) Close(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrDataCarrierLeaseInvalid
	}
	c.mu.Lock()
	if c.closed {
		done := c.runDone
		c.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.closed = true
	registration := c.register
	c.register = nil
	hub := c.hub
	ownHub := c.ownHub
	cancelRun := c.runCancel
	runDone := c.runDone
	c.mu.Unlock()
	if registration != nil {
		_ = registration.Close()
	}
	if cancelRun != nil {
		cancelRun()
	}
	if ownHub && hub != nil {
		if err := hub.Close(); err != nil {
			return err
		}
	}
	// The shared hub/manager owns the active pool and remains alive for other
	// tunnel routes. Closing one carrier only unregisters its route.
	if runDone != nil {
		select {
		case <-runDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (c *DataCarrierLeaseCarrier) isClosed() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	return closed
}

func (c *DataCarrierLeaseCarrier) dialOrigin(ctx context.Context, target LeaseTarget) (io.ReadWriteCloser, error) {
	var connection io.ReadWriteCloser
	var err error
	if strings.EqualFold(target.Scheme, "file") {
		connection, err = dialFileOrigin(c.inboxPath, target.Address)
	} else if c.dialer != nil {
		connection, err = c.dialer(ctx, target)
	} else {
		connection, err = dialLeaseOrigin(ctx, target)
	}
	// A visitor's own cancellation says nothing about the app.
	if ctx.Err() == nil {
		c.mu.Lock()
		health := c.health
		c.mu.Unlock()
		health.Observe("origin", err)
	}
	return connection, err
}

// startOriginHealth begins watching the app once the temporary tunnel is ready: every origin dial counts,
// and a small TCP probe covers the time without visitors. Changes are reported to whoever owns
// the lease (the dispatch layer) through the report hub.
func (c *DataCarrierLeaseCarrier) startOriginHealth(ctx context.Context, lease Lease) {
	// A shared file has no app to watch: each visit opens the file again.
	if lease.LazyLifecycle != nil || strings.TrimSpace(lease.Target.Address) == "" || strings.EqualFold(lease.Target.Scheme, "file") {
		return
	}
	tracker := originhealth.New(func(event originhealth.Event) { leaseOriginReports.report(lease.ID, event) }, 0, nil)
	c.mu.Lock()
	c.health = tracker
	c.mu.Unlock()
	target := lease.Target
	network := "tcp"
	if strings.EqualFold(strings.TrimSpace(target.Scheme), "unix") {
		network = "unix"
	}
	go func() {
		defer safego.Report()
		tracker.Probe(ctx, "origin", c.originProbeInterval, func(probeCtx context.Context) error {
			return probeLeaseOrigin(probeCtx, network, target.Address, 3*time.Second)
		})
	}()
}

// probeLeaseOrigin is the idle-time origin probe. It dials with the same
// LocalhostDialer as visitor traffic: through the system resolver, "localhost"
// is 127.0.0.1 only on hosts whose /etc/hosts lists no ::1 for it, and an app
// listening on ::1 alone was reported origin_unavailable while visitors reached it.
func probeLeaseOrigin(ctx context.Context, network, address string, timeout time.Duration) error {
	dialer := &tunnelmanager.LocalhostDialer{Dialer: net.Dialer{Timeout: timeout}}
	connection, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return err
	}
	return connection.Close()
}

// withPublicHost returns the target carrying the temporary tunnel's public name, which every TLS connection to an https
// origin on localhost or an IP literal sends as SNI: the start probes as well as visitors' streams.
func withPublicHost(target LeaseTarget, endpoint string) LeaseTarget {
	if parsed, err := url.Parse(endpoint); err == nil {
		target.PublicHost = parsed.Hostname()
	}
	return target
}

func dialLeaseOrigin(ctx context.Context, target LeaseTarget) (io.ReadWriteCloser, error) {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if strings.TrimSpace(target.Address) == "" {
		return nil, ErrDataCarrierLeaseInvalid
	}
	dialer := &tunnelmanager.LocalhostDialer{}
	var (
		connection net.Conn
		err        error
	)
	if scheme == "unix" {
		connection, err = dialer.DialContext(ctx, "unix", target.Address)
	} else {
		connection, err = dialer.DialContext(ctx, "tcp", target.Address)
	}
	if err != nil {
		return nil, err
	}
	if scheme != "https" {
		return connection, nil
	}
	host := target.Address
	if parsed, _, splitErr := net.SplitHostPort(target.Address); splitErr == nil {
		host = strings.Trim(parsed, "[]")
	}
	serverName := host
	if target.PublicHost != "" && connectorprotocol.OriginHostIsLocalhostOrIP(target.Address) {
		serverName = target.PublicHost
	}
	tlsConnection := tls.Client(connection, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName})
	if err := tlsConnection.HandshakeContext(ctx); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return tlsConnection, nil
}

func (c *DataCarrierLeaseCarrier) forward(ctx context.Context, stream *connector.DataCarrierStream, target LeaseTarget, lazy bool, lease Lease) error {
	if stream == nil {
		return ErrDataCarrierLeaseInvalid
	}
	target = withPublicHost(target, lease.Endpoint)
	// Public HTTP traffic is inspectable like browser traffic: sniff the
	// start line without consuming bytes, and only then take the capturing
	// path. Non-HTTP bytes (including TCP/unix origins, which stay opaque)
	// keep the exact raw path below.
	if c != nil && c.inspector != nil && isLeaseHTTPScheme(target.Scheme) {
		// A Host header to apply needs the parsed request too: a byte copy would hand the origin the visitor's public Host.
		if identity := leaseCaptureIdentity(lease, c.browserRouteGeneration); identity != nil && (c.inspector.Enabled(identity.ResourceID) || target.HostHeader != "") {
			buffered := bufio.NewReader(stream)
			if peekHTTPExchange(buffered) {
				return c.forwardPublicHTTP(ctx, stream, buffered, target, lease, *identity)
			}
			return c.forwardRaw(ctx, stream, buffered, target, lazy)
		}
	}
	return c.forwardRaw(ctx, stream, stream, target, lazy)
}

// forwardPublicHTTP forwards one public HTTP request with inspector capture
// under the lease identity. Malformed HTTP gets a minimal 400; the raw path
// never sees partial parses because sniffing consumed nothing.
func (c *DataCarrierLeaseCarrier) forwardPublicHTTP(ctx context.Context, stream *connector.DataCarrierStream, buffered *bufio.Reader, target LeaseTarget, lease Lease, identity tunnelmanager.CaptureIdentity) error {
	defer stream.Close()
	dialWait := c.dialWait
	if lease.LazyLifecycle != nil && dialWait > LazyOriginConnectTimeout {
		dialWait = LazyOriginConnectTimeout
	}
	verification := "not_applicable"
	if target.Scheme == "https" {
		verification = "system"
	}
	route := c.leaseHTTPRoute(lease.ID, target, verification, dialWait)
	c.registerReplay(route, target, &identity)
	transport := c.leaseHTTPTransport(target)
	defer transport.CloseIdleConnections()
	forwarder := tunnelmanager.OriginStreamForwarder{Transport: transport, Inspector: c.inspector}
	return forwarder.ServePublicHTTP(ctx, stream, buffered, route, identity)
}

func (c *DataCarrierLeaseCarrier) forwardRaw(ctx context.Context, stream *connector.DataCarrierStream, source io.Reader, target LeaseTarget, lazy bool) error {
	originCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dialCtx := originCtx
	dialCancel := func() {}
	if lazy {
		dialCtx, dialCancel = context.WithTimeout(originCtx, LazyOriginConnectTimeout)
	}
	origin, err := c.dialOrigin(dialCtx, target)
	dialCancel()
	if err != nil {
		// An HTTP visitor gets the typed 502 the edge turns into its "app not responding" page, as
		// the inspected path does; a bare close reached the edge as "unexpected EOF" (canary 2026-11-30).
		if isLeaseHTTPScheme(target.Scheme) && ctx.Err() == nil {
			_ = tunnelmanager.WriteOriginFailure(stream, err)
		}
		_ = stream.Close()
		return leaseOriginConnectFailure{cause: err}
	}
	defer closeWithTimeout(origin, c.closeWait)
	stopClose := context.AfterFunc(originCtx, func() {
		_ = stream.Close()
		_ = origin.Close()
	})
	defer stopClose()
	copyDone := make(chan error, 2)
	go func() {
		defer safego.Report()
		_, copyErr := io.Copy(origin, source)
		copyDone <- copyErr
	}()
	go func() {
		defer safego.Report()
		_, copyErr := io.Copy(stream, origin)
		copyDone <- copyErr
	}()
	var firstErr error
	select {
	case firstErr = <-copyDone:
	case <-originCtx.Done():
	}
	cancel()
	_ = stream.Close()
	_ = origin.Close()
	if firstErr != nil && !errors.Is(firstErr, io.EOF) && !errors.Is(firstErr, net.ErrClosed) && !errors.Is(firstErr, io.ErrClosedPipe) && !errors.Is(firstErr, context.Canceled) && !peerDroppedStream(firstErr) {
		return &RetryableCarrierError{Err: errors.Join(ErrDataCarrierLeaseForward, firstErr)}
	}
	return nil
}

// peerDroppedStream reports the edge resetting a visitor's stream without an error code, on either carrier: the visitor
// left. A reset with a code, our own reset and a lost carrier session are failures.
func peerDroppedStream(err error) bool {
	var carried *yamux.StreamError
	if errors.As(err, &carried) {
		return carried.Remote && carried.ErrorCode == 0
	}
	var reset *quic.StreamError
	return errors.As(err, &reset) && reset.Remote && reset.ErrorCode == 0
}

func closeWithTimeout(stream io.Closer, timeout time.Duration) error {
	if stream == nil {
		return nil
	}
	if timeout <= 0 {
		return stream.Close()
	}
	result := make(chan error, 1)
	go func() { result <- stream.Close() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-timer.C:
		return context.DeadlineExceeded
	}
}

func validateLeaseCarrierIdentity(identity connector.DataCarrierIdentity) error {
	if connectorprotocol.ValidateIdentifier(identity.AccountID) != nil || connectorprotocol.ValidateIdentifier(identity.HostID) != nil || connectorprotocol.ValidateIdentifier(identity.TunnelID) != nil || connectorprotocol.ValidateIdentifier(identity.ConnectorID) != nil || connectorprotocol.ValidateIdentifier(identity.SessionID) != nil || identity.ProcessGeneration == 0 || identity.Generation == 0 {
		return ErrDataCarrierLeaseInvalid
	}
	return nil
}

func leaseIdentityMatches(identity connector.DataCarrierIdentity, open connector.StreamOpen) bool {
	return open.AccountID == identity.AccountID && open.TunnelID == identity.TunnelID && open.ConnectorID == identity.ConnectorID && open.SessionID == identity.SessionID && open.ProcessGeneration == identity.ProcessGeneration && open.Generation == identity.Generation
}

func (c *DataCarrierLeaseCarrier) String() string {
	if c == nil {
		return "tunnel-data-carrier<nil>"
	}
	return fmt.Sprintf("tunnel-data-carrier<%s/%d>", c.identity.ConnectorID, c.identity.Generation)
}

var _ Carrier = (*DataCarrierLeaseCarrier)(nil)
