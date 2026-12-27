package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"

	yamux "github.com/libp2p/go-yamux/v5"
	runtimeadmission "github.com/pinksaucepasta/paperboat/shared/admission"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrRuntimeRouteRegistryInvalid       = errors.New("invalid data-carrier tunnel registry entry")
	ErrRuntimeRouteRegistryClosed        = errors.New("data-carrier tunnel registry is closed")
	ErrRuntimeRouteRegistryConflict      = errors.New("data-carrier tunnel route conflicts with an existing route")
	ErrRuntimeRouteRegistryStale         = errors.New("stale data-carrier tunnel route registration")
	ErrRuntimeRouteRegistryUnavailable   = errors.New("data-carrier tunnel carrier unavailable")
	ErrRuntimeRouteTransport             = errors.New("data-carrier tunnel transport failed")
	ErrRuntimeRouteResponseHeaderTimeout = errors.New("data-carrier tunnel response headers timed out")
)

const (
	runtimeRouteDefaultOpenTimeout = 10 * time.Second
	// originFirstByteTimeout is how long the app may take to start its response once it has the
	// whole request (Cloudflare's 100 s). It is not the control-plane timeout: report exports and
	// non-streaming AI calls run for tens of seconds.
	originFirstByteTimeout        = 100 * time.Second
	runtimeRouteMaxResponseHeader = 64 << 10
)

var errRuntimeRouteReplaced = errors.New("tunnel carrier route replaced before response headers")

// RuntimeRoute describes one ready machine runtime route bound to
// one authenticated edge carrier. Identity is copied from Server when the
// route is attached and is never accepted as a mutable authorization token.
type RuntimeRoute struct {
	RouteID                              string
	Hostname                             string
	Kind                                 string
	Revision                             uint64
	Identity                             datacarrier.Identity
	Server                               *datacarrier.Server
	EdgeNodeID                           string
	EdgeProcessEpoch                     string
	EdgeCarrierServerSPKISHA256          string
	EdgeCarrierServerCertificateChainPEM string
	AttachmentGeneration                 uint64
	ConfigContentHash                    string
	Endpoint                             string
	ExpiresAt                            time.Time
	MachineIdentityPublicKey             string
	MachineIdentityThumbprint            string
}

type RuntimeRouteRegistryConfig struct {
	BaseDomain   string
	ProcessEpoch string
}

type RuntimeRouteRegistry struct {
	baseDomain   string
	processEpoch string
	done         chan struct{}
	closeOnce    sync.Once
	mu           sync.RWMutex
	closed       bool
	byRoute      map[string]*runtimeRouteEntry
	byHost       map[string]*runtimeRouteEntry
	// standby holds the routes newer carriers of the same machine replaced (worker handovers), by route
	// id, oldest first: their open streams finish (a browser terminal held through two updates is on the
	// one two back) and a failed request may retry on the newest.
	standby map[string][]*runtimeRouteEntry
	// lost records hosts whose only carrier just ended, so a request holds for the re-attach.
	lost lostCarriers
}

type runtimeRouteEntry struct {
	route RuntimeRoute
	host  string
	done  chan struct{}
	once  sync.Once
}

func (e *runtimeRouteEntry) close() {
	if e == nil {
		return
	}
	e.once.Do(func() { close(e.done) })
}

func NewRuntimeRouteRegistry(config RuntimeRouteRegistryConfig) (*RuntimeRouteRegistry, error) {
	baseDomain := normalizeRuntimeHost(config.BaseDomain)
	if config.BaseDomain != "" && !validRuntimeDomain(baseDomain) {
		return nil, ErrRuntimeRouteRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(config.ProcessEpoch) != nil {
		return nil, ErrRuntimeRouteRegistryInvalid
	}
	return &RuntimeRouteRegistry{
		baseDomain: baseDomain, processEpoch: config.ProcessEpoch,
		done: make(chan struct{}), byRoute: make(map[string]*runtimeRouteEntry),
		byHost: make(map[string]*runtimeRouteEntry), standby: make(map[string][]*runtimeRouteEntry),
	}, nil
}

// Attach publishes an authenticated route only after validating that the
// server identity, route identity, generation, and host are consistent. A
// newer config generation or process generation replaces an older entry; a
// stale server can never remove that replacement through its Done callback.
func (r *RuntimeRouteRegistry) Attach(route RuntimeRoute) error {
	if r == nil {
		return ErrRuntimeRouteRegistryInvalid
	}
	validated, err := r.validateRoute(route)
	if err != nil {
		return err
	}
	entry := &runtimeRouteEntry{route: validated, host: normalizeRuntimeHost(validated.Hostname), done: make(chan struct{})}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrRuntimeRouteRegistryClosed
	}
	old := r.byRoute[validated.RouteID]
	for _, standby := range r.standby[validated.RouteID] {
		// A standby's carrier re-reads its held admission, whose hold sets its own expiry.
		previous := standby.route
		previous.ExpiresAt = validated.ExpiresAt
		if old != nil && sameRuntimeRoute(previous, validated) {
			standby.route.ExpiresAt = validated.ExpiresAt
			r.mu.Unlock()
			return nil
		}
	}
	if old != nil {
		// A renewed lease updates only its deadline. Preserve the entry
		// and active streams; renewal is not an attachment replacement.
		previous := old.route
		previous.ExpiresAt = validated.ExpiresAt
		if sameRuntimeRoute(previous, validated) {
			old.route.ExpiresAt = validated.ExpiresAt
			r.mu.Unlock()
			return nil
		}
		if !newerRuntimeRoute(old.route, validated) && !redialedRuntimeRoute(old.route, validated) {
			r.mu.Unlock()
			return ErrRuntimeRouteRegistryStale
		}
	}
	if occupied := r.byHost[entry.host]; occupied != nil && occupied.route.RouteID != validated.RouteID {
		r.mu.Unlock()
		return ErrRuntimeRouteRegistryConflict
	}
	if old != nil {
		r.retireLocked(old, validated)
		delete(r.byHost, old.host)
	}
	r.byRoute[validated.RouteID] = entry
	r.byHost[entry.host] = entry
	r.mu.Unlock()
	go r.watchEntry(entry)
	return nil
}

// AttachAdmission converts one fully validated server admission into a ready
// route. The authenticated Server identity is authoritative; a caller cannot
// attach a route by supplying a different Identity value.
func (r *RuntimeRouteRegistry) AttachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil {
		return ErrRuntimeRouteRegistryInvalid
	}
	if err := admission.Validate(time.Now().UTC(), admission.EdgeNodeID); err != nil {
		return ErrRuntimeRouteRegistryInvalid
	}
	if server.Identity() != admission.Identity {
		return ErrRuntimeRouteRegistryStale
	}
	return r.Attach(RuntimeRoute{
		RouteID: admission.RouteID, Hostname: admission.Hostname, Kind: admission.RouteKind,
		Revision: admission.RouteRevision, Identity: admission.Identity, Server: server,
		EdgeNodeID:                           admission.EdgeNodeID,
		EdgeProcessEpoch:                     admission.EdgeProcessEpoch,
		EdgeCarrierServerSPKISHA256:          admission.EdgeCarrierServerSPKISHA256,
		EdgeCarrierServerCertificateChainPEM: admission.EdgeCarrierServerCertificateChainPEM,
		AttachmentGeneration:                 admission.AttachmentGeneration,
		ConfigContentHash:                    admission.ConfigContentHash, Endpoint: admission.Endpoint,
		ExpiresAt: admission.ExpiresAt, MachineIdentityPublicKey: admission.MachineIdentityPublicKey,
		MachineIdentityThumbprint: admission.MachineIdentityThumbprint,
	})
}

func (r *RuntimeRouteRegistry) validateRoute(route RuntimeRoute) (RuntimeRoute, error) {
	if route.Server == nil || connectorprotocol.ValidateIdentifier(route.RouteID) != nil || route.Revision == 0 || route.Kind != runtimewire.RouteKind || route.AttachmentGeneration == 0 {
		return RuntimeRoute{}, ErrRuntimeRouteRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(route.EdgeProcessEpoch) != nil || route.EdgeProcessEpoch != r.processEpoch {
		return RuntimeRoute{}, ErrRuntimeRouteRegistryInvalid
	}
	host := normalizeRuntimeHost(route.Hostname)
	if !validRuntimeHost(host) || r.baseDomain != "" && !runtimeHostInBaseDomain(host, r.baseDomain) {
		return RuntimeRoute{}, ErrRuntimeRouteRegistryInvalid
	}
	identity := route.Server.Identity()
	if err := identity.Validate(); err != nil {
		return RuntimeRoute{}, ErrRuntimeRouteRegistryInvalid
	}
	if route.Identity != (datacarrier.Identity{}) && route.Identity != identity {
		return RuntimeRoute{}, ErrRuntimeRouteRegistryInvalid
	}
	route.Hostname = host
	route.Identity = identity
	return route, nil
}

func (r *RuntimeRouteRegistry) watchEntry(entry *runtimeRouteEntry) {
	defer safego.Report()
	if entry == nil || entry.route.Server == nil {
		return
	}
	select {
	case <-entry.route.Server.Done():
		r.detachEntry(entry)
	case <-r.done:
	}
}

func (r *RuntimeRouteRegistry) detachEntry(entry *runtimeRouteEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeStandbyLocked(entry.route.RouteID, func(standby *runtimeRouteEntry) bool { return standby == entry })
	if current := r.byRoute[entry.route.RouteID]; current == entry {
		delete(r.byRoute, entry.route.RouteID)
		delete(r.byHost, entry.host)
		entry.close()
		r.promoteStandbyLocked(entry.route.RouteID)
		if _, kept := r.byRoute[entry.route.RouteID]; !kept {
			r.lost.mark(entry.host)
		}
	}
}

// Detach removes a route only when its exact identity and revision are still
// current. It is idempotent for an already-replaced or absent route.
func (r *RuntimeRouteRegistry) Detach(routeID string, identity datacarrier.Identity, revision uint64) error {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil || revision == 0 {
		return ErrRuntimeRouteRegistryInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	// The current entry first: after a redial its standby has the same identity and revision, and matching the
	// standby alone left the live carrier serving a withdrawn route.
	entry := r.byRoute[routeID]
	if entry == nil || entry.route.Revision != revision || entry.route.Identity != identity {
		if r.removeStandbyLocked(routeID, func(standby *runtimeRouteEntry) bool {
			return standby.route.Revision == revision && standby.route.Identity == identity
		}) || entry == nil {
			return nil
		}
		return ErrRuntimeRouteRegistryStale
	}
	r.dropStandbyLocked(routeID)
	delete(r.byRoute, routeID)
	delete(r.byHost, entry.host)
	entry.close()
	return nil
}

// DetachAdmission removes the exact server admission that server (the releasing carrier connection) attached. A
// stale callback from a released or replaced attachment cannot remove the current route, even if it reuses the same
// route ID; after a redial both connections hold the same admission, so the connection tells them apart.
func (r *RuntimeRouteRegistry) DetachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil || connectorprotocol.ValidateIdentifier(admission.RouteID) != nil || admission.AttachmentGeneration == 0 {
		return ErrRuntimeRouteRegistryInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	matches := func(route RuntimeRoute) bool {
		return route.Server == server && route.AttachmentGeneration == admission.AttachmentGeneration && route.Identity == admission.Identity && route.Revision == admission.RouteRevision && route.EdgeProcessEpoch == admission.EdgeProcessEpoch
	}
	entry := r.byRoute[admission.RouteID]
	if entry == nil || !matches(entry.route) {
		if r.removeStandbyLocked(admission.RouteID, func(standby *runtimeRouteEntry) bool { return matches(standby.route) }) || entry == nil {
			return nil
		}
		return ErrRuntimeRouteRegistryStale
	}
	// Another connection with the same admission (a redial) serves on at once; its own handler ends it on a withdrawal.
	r.removeStandbyLocked(admission.RouteID, func(standby *runtimeRouteEntry) bool {
		same := standby.route
		same.Server, same.ExpiresAt = entry.route.Server, entry.route.ExpiresAt
		return !sameRuntimeRoute(entry.route, same)
	})
	delete(r.byRoute, admission.RouteID)
	delete(r.byHost, entry.host)
	entry.close()
	r.promoteStandbyLocked(admission.RouteID)
	if _, kept := r.byRoute[admission.RouteID]; !kept && serverDone(entry.route.Server) {
		r.lost.mark(entry.host) // the carrier closed (not a withdrawal); the machine re-dials
	}
	return nil
}

func (r *RuntimeRouteRegistry) acquire(host string) (RuntimeRoute, <-chan struct{}, bool) {
	if r == nil {
		return RuntimeRoute{}, nil, false
	}
	normalized := normalizeRuntimeHost(host)
	r.mu.RLock()
	entry, ok := r.byHost[normalized]
	if !ok {
		r.mu.RUnlock()
		return RuntimeRoute{}, nil, false
	}
	value, done := entry.route, entry.done
	value.Hostname = normalized
	r.mu.RUnlock()
	return value, done, true
}

// HeldHosts lists the hostnames whose carrier is attached here and still live: what this node serves, which a node
// mesh announces to its peers (a visitor who reaches another node is forwarded here).
func (r *RuntimeRouteRegistry) HeldHosts() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	hosts := make([]string, 0, len(r.byHost))
	for host, entry := range r.byHost {
		if heldRuntimeEntry(entry) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// Moved reports whether host's carrier here only finishes what it serves: its machine moved to other edges.
func (r *RuntimeRouteRegistry) Moved(host string) bool {
	route, ok := r.Lookup(host)
	return ok && route.Server.Moved()
}

func heldRuntimeEntry(entry *runtimeRouteEntry) bool {
	route := entry.route
	if route.Server == nil || route.Server.Moved() {
		return false
	}
	select {
	case <-route.Server.Done():
		return false
	default:
		return true
	}
}

func (r *RuntimeRouteRegistry) Lookup(host string) (RuntimeRoute, bool) {
	if r == nil {
		return RuntimeRoute{}, false
	}
	normalized := normalizeRuntimeHost(host)
	r.mu.RLock()
	entry, ok := r.byHost[normalized]
	if !ok {
		r.mu.RUnlock()
		return RuntimeRoute{}, false
	}
	route := entry.route
	route.Hostname = normalized
	r.mu.RUnlock()
	return route, true
}

// RouteState implements the gateway readiness projection. A route appears
// ready only while its exact authenticated carrier is still registered.
// Pending admissions are deliberately invisible, so public traffic cannot
// race ahead of the carrier handshake and route attachment.
func (r *RuntimeRouteRegistry) RouteState(host string) (string, string, string, bool) {
	route, ok := r.Lookup(host)
	if !ok || route.Server == nil {
		return "", "", "", false
	}
	select {
	case <-route.Server.Done():
		return "", "", "", false
	default:
		return route.Kind, "ready", "", true
	}
}

func (r *RuntimeRouteRegistry) Route(routeID string) (RuntimeRoute, bool) {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil {
		return RuntimeRoute{}, false
	}
	r.mu.RLock()
	entry, ok := r.byRoute[routeID]
	if !ok {
		r.mu.RUnlock()
		return RuntimeRoute{}, false
	}
	route := entry.route
	r.mu.RUnlock()
	return route, true
}

func (r *RuntimeRouteRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.byRoute)
}

// Snapshot returns a deterministic copy of current routes for reconciliation
// and shutdown. Server pointers are handles owned by the datacarrier service;
// this registry never closes them as part of a route removal.
func (r *RuntimeRouteRegistry) Snapshot() []RuntimeRoute {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	result := make([]RuntimeRoute, 0, len(r.byRoute))
	for _, entry := range r.byRoute {
		result = append(result, entry.route)
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool {
		return result[i].RouteID < result[j].RouteID
	})
	return result
}

func (r *RuntimeRouteRegistry) Done() <-chan struct{} {
	if r == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return r.done
}

func (r *RuntimeRouteRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		for _, entry := range r.byRoute {
			entry.close()
		}
		for _, entries := range r.standby {
			for _, entry := range entries {
				entry.close()
			}
		}
		r.standby = make(map[string][]*runtimeRouteEntry)
		r.byRoute = make(map[string]*runtimeRouteEntry)
		r.byHost = make(map[string]*runtimeRouteEntry)
		r.mu.Unlock()
		close(r.done)
	})
	return nil
}

func sameRuntimeRoute(left, right RuntimeRoute) bool {
	return left.RouteID == right.RouteID && left.Hostname == right.Hostname && left.Kind == right.Kind && left.Revision == right.Revision && left.Identity == right.Identity && left.Server == right.Server && left.EdgeNodeID == right.EdgeNodeID && left.EdgeProcessEpoch == right.EdgeProcessEpoch && left.AttachmentGeneration == right.AttachmentGeneration && left.ConfigContentHash == right.ConfigContentHash && left.Endpoint == right.Endpoint && left.ExpiresAt.Equal(right.ExpiresAt) && left.MachineIdentityPublicKey == right.MachineIdentityPublicKey && left.MachineIdentityThumbprint == right.MachineIdentityThumbprint
}

// redialedRuntimeRoute is the same registration (route, session, generations) arriving on another
// live connection of the same host session: a redial during an edge handover. It is not stale; the newer
// connection replaces the older one, which stays as a standby while its streams finish (retireLocked).
// Refusing it logged a route attach refusal for a route that kept serving (2026-11-12, gate .8).
func redialedRuntimeRoute(old, next RuntimeRoute) bool {
	if next.Server == nil || next.Server == old.Server {
		return false
	}
	select {
	case <-next.Server.Done():
		return false
	default:
	}
	next.Server, next.ExpiresAt = old.Server, old.ExpiresAt
	return sameRuntimeRoute(old, next)
}

func newerRuntimeRoute(old, next RuntimeRoute) bool {
	if next.RouteID != old.RouteID || next.Hostname != old.Hostname || next.Kind != old.Kind ||
		next.Identity.AccountID != old.Identity.AccountID || next.Identity.HostID != old.Identity.HostID ||
		next.Identity.TunnelID != old.Identity.TunnelID || next.Identity.ConnectorID != old.Identity.ConnectorID || next.EdgeNodeID != old.EdgeNodeID {
		return false
	}
	if next.AttachmentGeneration != 0 && old.AttachmentGeneration != 0 && next.AttachmentGeneration < old.AttachmentGeneration {
		return false
	}
	if next.EdgeProcessEpoch != old.EdgeProcessEpoch || next.Identity.ProcessGeneration < old.Identity.ProcessGeneration || next.Identity.Generation < old.Identity.Generation {
		return false
	}
	// A host restart keeps the worker generation but opens a new session; the server fences that new
	// attachment with a higher generation, so it replaces the old (dead, not yet closed) carrier at once.
	if next.Identity.ProcessGeneration == old.Identity.ProcessGeneration && next.Identity.SessionID != old.Identity.SessionID && (old.AttachmentGeneration == 0 || next.AttachmentGeneration <= old.AttachmentGeneration) {
		return false
	}
	return next.AttachmentGeneration > old.AttachmentGeneration || next.Identity.ProcessGeneration > old.Identity.ProcessGeneration || next.Identity.Generation > old.Identity.Generation || next.Revision > old.Revision
}

func normalizeRuntimeHost(value string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.TrimSuffix(host, ".")
}

func validRuntimeDomain(value string) bool {
	return validRuntimeHost(value)
}

func validRuntimeHost(value string) bool {
	if value == "" || len(value) > 253 || strings.ContainsAny(value, "/:@[] 	\r\n") || net.ParseIP(value) != nil {
		return false
	}
	labels := strings.Split(value, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if char != '-' && (char < 'a' || char > 'z') && (char < '0' || char > '9') {
				return false
			}
		}
	}
	return true
}

func runtimeHostInBaseDomain(host, base string) bool {
	suffix := "." + base
	prefix, ok := strings.CutSuffix(host, suffix)
	return ok && prefix != "" && !strings.Contains(prefix, ".")
}

// RuntimeRouteTransport speaks HTTP directly over an authenticated
// edge Server. It is a streaming RoundTripper: request and response bodies
// stay on the carrier stream and cancellation closes the stream immediately.
type RuntimeRouteTransport struct {
	registry      *RuntimeRouteRegistry
	openWait      time.Duration
	firstByteWait time.Duration
}

type RuntimeRouteTransportConfig struct {
	Registry          *RuntimeRouteRegistry
	StreamOpenTimeout time.Duration
	// ResponseHeaderTimeout bounds the app's time to first byte; zero is originFirstByteTimeout.
	ResponseHeaderTimeout time.Duration
}

func NewRuntimeRouteTransport(config RuntimeRouteTransportConfig) (*RuntimeRouteTransport, error) {
	if config.Registry == nil {
		return nil, ErrRuntimeRouteRegistryInvalid
	}
	if config.StreamOpenTimeout == 0 {
		config.StreamOpenTimeout = runtimeRouteDefaultOpenTimeout
	}
	if config.ResponseHeaderTimeout == 0 {
		config.ResponseHeaderTimeout = originFirstByteTimeout
	}
	if config.StreamOpenTimeout <= 0 || config.StreamOpenTimeout > time.Minute || config.ResponseHeaderTimeout < 0 {
		return nil, ErrRuntimeRouteRegistryInvalid
	}
	return &RuntimeRouteTransport{registry: config.Registry, openWait: config.StreamOpenTimeout, firstByteWait: config.ResponseHeaderTimeout}, nil
}

func (t *RuntimeRouteTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.registry == nil || request == nil || request.URL == nil {
		return nil, ErrRuntimeRouteTransport
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	host := request.Host
	if host == "" {
		host = request.URL.Host
	}
	candidates := t.registry.candidates(host)
	if len(candidates) == 0 && t.registry.lost.recent(normalizeRuntimeHost(host)) {
		// The route's carrier just ended; hold for the machine's re-attach instead of an instant 503.
		awaitCarrier(request.Context(), carrierReattachWait, func() bool {
			candidates = t.registry.candidates(host)
			return len(candidates) > 0
		})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: route is not ready", ErrRuntimeRouteRegistryUnavailable)
	}
	return t.roundTripCandidates(request, host, candidates)
}

// roundTripRoute sends request over one carrier of its route. sent reports whether request bytes
// may have reached the host; last lets it use a carrier whose host is draining.
// A runtime stream (the console's browser terminal) is carried as it is: it is neither counted against the edge allowance nor
// slowed down. Terminal traffic is tiny and a slowed terminal is a broken product.
func (t *RuntimeRouteTransport) roundTripRoute(request *http.Request, host string, route RuntimeRoute, revoked <-chan struct{}, last bool) (_ *http.Response, sent bool, _ error) {
	lease, err := runtimeadmission.Admit(request.Context(), time.Time{}, revoked)
	if err != nil {
		return nil, false, err
	}
	openContext, cancelOpen := context.WithTimeout(lease.Context(), t.openWait)
	defer cancelOpen()
	openStream := route.Server.OpenStreamWithLifetime
	if last {
		openStream = route.Server.OpenLastResortStream
	}
	stream, err := openStream(openContext, lease.Context(), connectorprotocol.StreamOpen{
		Protocol:          connectorprotocol.ProtocolName,
		Version:           connectorprotocol.ProtocolVersion,
		AccountID:         route.Identity.AccountID,
		TunnelID:          route.Identity.TunnelID,
		ConnectorID:       route.Identity.ConnectorID,
		SessionID:         route.Identity.SessionID,
		ProcessGeneration: route.Identity.ProcessGeneration,
		Generation:        route.Identity.Generation,
		RouteID:           route.RouteID,
		RequestID:         requestIDFor(request),
		Kind:              runtimeStreamKind(request),
		SupportReference:  requestSupportReference(request),
	})
	if err != nil {
		lease.Close()
		if t.routeReplaced(request, host, route) {
			return nil, false, errors.Join(ErrRuntimeRouteTransport, errRuntimeRouteReplaced, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, false, err
		}
		return nil, false, errors.Join(ErrRuntimeRouteTransport, err)
	}
	response, err := exchangeOnCarrier(request, stream, lease.Context(), lease.Close, route.Hostname, t.firstByteWait)
	if err != nil {
		if t.routeReplaced(request, host, route) {
			err = errors.Join(errRuntimeRouteReplaced, err)
		}
		return nil, true, errors.Join(ErrRuntimeRouteTransport, err)
	}
	return response, true, nil
}

func runtimeStreamKind(request *http.Request) string {
	if request != nil && strings.EqualFold(strings.TrimSpace(request.Header.Get("Upgrade")), "websocket") {
		return "websocket"
	}
	if request != nil && strings.HasPrefix(strings.ToLower(request.Header.Get("Content-Type")), "application/grpc") {
		return "grpc"
	}
	return "https"
}

type runtimeRouteResponseBody struct {
	body             io.ReadCloser
	stream           io.Closer
	stopCancel       func() bool
	writeDone        <-chan error
	closeRequestBody func() error
	lifetimeCancel   context.CancelFunc
	once             sync.Once
	err              error
}

func (b *runtimeRouteResponseBody) Read(payload []byte) (int, error) {
	if b == nil || b.body == nil {
		return 0, io.EOF
	}
	n, err := b.body.Read(payload)
	if err != nil {
		if closeErr := b.Close(); closeErr != nil {
			if err == io.EOF {
				return n, closeErr
			}
			return n, errors.Join(err, closeErr)
		}
	}
	return n, err
}

func (b *runtimeRouteResponseBody) Close() error {
	if b == nil {
		return nil
	}
	b.once.Do(func() {
		stopStreamLifetime(b.lifetimeCancel)
		if b.stopCancel != nil {
			b.stopCancel()
		}
		if b.closeRequestBody != nil {
			b.err = joinPrivateStreamError(b.err, b.closeRequestBody())
		}
		if b.stream != nil {
			b.err = joinPrivateStreamError(b.err, b.stream.Close())
		}
		if b.body != nil {
			b.err = joinPrivateStreamError(b.err, b.body.Close())
		}
		if b.writeDone != nil {
			b.err = joinPrivateStreamError(b.err, <-b.writeDone)
		}
	})
	return b.err
}

func expectedPrivateStreamClose(err error) bool {
	current := err
	for depth := 0; current != nil && depth < 8; depth++ {
		if stopped, ok := current.(*proxyUploadStopped); ok && stopped != nil {
			return uploadReadTimeout(stopped.cause)
		}
		wrapper, ok := current.(interface{ Unwrap() error })
		if !ok {
			break
		}
		current = wrapper.Unwrap()
	}
	return err == nil || requestErrorLeaves(err, func(leaf error) bool {
		return leaf == io.EOF || leaf == net.ErrClosed || leaf == io.ErrClosedPipe || leaf == http.ErrBodyReadAfterClose || leaf == context.Canceled || leaf == yamux.ErrStreamReset || leaf == yamux.ErrStreamClosed
	}, true)
}

func stopStreamLifetime(cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
}

func joinPrivateStreamError(existing, err error) error {
	if expectedPrivateStreamClose(err) {
		return existing
	}
	return errors.Join(existing, err)
}

// routeReplaced distinguishes local carrier withdrawal from caller cancellation.
func (t *RuntimeRouteTransport) routeReplaced(request *http.Request, host string, route RuntimeRoute) bool {
	current, _, ready := t.registry.acquire(host)
	return request.Context().Err() == nil && ready && current.RouteID == route.RouteID &&
		(current.Server != route.Server || current.Revision != route.Revision)
}
