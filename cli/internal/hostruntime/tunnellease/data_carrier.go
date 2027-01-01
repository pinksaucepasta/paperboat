// Package tunnellease holds a tunnel open: it registers with the server, connects the carrier to the edge and ends
// both when access ends.
package tunnellease

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrDataCarrierLeaseInvalid      = errors.New("invalid temporary tunnel data-carrier attachment")
	ErrDataCarrierLeaseClosed       = errors.New("temporary tunnel data-carrier attachment is closed")
	ErrDataCarrierLeaseRoute        = errors.New("temporary tunnel data-carrier route is not admitted")
	ErrDataCarrierLeaseIdentity     = errors.New("temporary tunnel data-carrier identity mismatch")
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

const (
	// One route can receive a burst as large as the carrier takes at once, so the queue must hold it
	// rather than close connections silently.
	defaultDataCarrierLeaseQueue = 1024
)

// DataCarrierLeaseHub is the single accept loop for one active carrier.
// Multiple foreground temporary tunnels must share a hub so an incoming stream cannot
// be consumed by the wrong temporary tunnel while another adapter is waiting.
type DataCarrierLeaseHub struct {
	active   *connector.ActiveDataCarrier
	identity connector.DataCarrierIdentity
	// edgeNodeID and edgeEpoch name the edge process at the other end, when known (the runtime carriers);
	// private access grants bind to it.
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
// a DataCarrierLeaseHub. It exposes no carrier-wide accept operation.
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

func validateLeaseCarrierIdentity(identity connector.DataCarrierIdentity) error {
	if connectorprotocol.ValidateIdentifier(identity.AccountID) != nil || connectorprotocol.ValidateIdentifier(identity.HostID) != nil || connectorprotocol.ValidateIdentifier(identity.TunnelID) != nil || connectorprotocol.ValidateIdentifier(identity.ConnectorID) != nil || connectorprotocol.ValidateIdentifier(identity.SessionID) != nil || identity.ProcessGeneration == 0 || identity.Generation == 0 {
		return ErrDataCarrierLeaseInvalid
	}
	return nil
}

func leaseIdentityMatches(identity connector.DataCarrierIdentity, open connector.StreamOpen) bool {
	return open.AccountID == identity.AccountID && open.TunnelID == identity.TunnelID && open.ConnectorID == identity.ConnectorID && open.SessionID == identity.SessionID && open.ProcessGeneration == identity.ProcessGeneration && open.Generation == identity.Generation
}
