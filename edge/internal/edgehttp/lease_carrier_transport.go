package edgehttp

import (
	"bufio"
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
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

var (
	ErrDataCarrierLeaseRegistryInvalid       = errors.New("invalid data-carrier tunnel registry entry")
	ErrDataCarrierLeaseRegistryClosed        = errors.New("data-carrier tunnel registry is closed")
	ErrDataCarrierLeaseRegistryConflict      = errors.New("data-carrier tunnel route conflicts with an existing route")
	ErrDataCarrierLeaseRegistryStale         = errors.New("stale data-carrier tunnel route registration")
	ErrDataCarrierLeaseRegistryUnavailable   = errors.New("data-carrier tunnel carrier unavailable")
	ErrDataCarrierLeaseTransport             = errors.New("data-carrier tunnel transport failed")
	ErrDataCarrierLeaseResponseHeaderTimeout = errors.New("data-carrier tunnel response headers timed out")
)

const (
	dataCarrierLeaseDefaultOpenTimeout = 10 * time.Second
	// originFirstByteTimeout is how long the app may take to start its response once it has the
	// whole request (Cloudflare's 100 s). It is not the control-plane timeout: report exports and
	// non-streaming AI calls run for tens of seconds.
	originFirstByteTimeout            = 100 * time.Second
	dataCarrierLeaseMaxResponseHeader = 64 << 10
)

var errLeaseRouteReplaced = errors.New("tunnel carrier route replaced before response headers")

// DataCarrierLeaseRoute describes one ready canonical tunnel route bound to
// one authenticated edge carrier. Identity is copied from Server when the
// route is attached and is never accepted as a mutable authorization token.
type DataCarrierLeaseRoute struct {
	RouteID                              string
	Hostname                             string
	Kind                                 string
	Revision                             uint64
	Identity                             datacarrier.Identity
	Server                               *datacarrier.Server
	TunnelID                             string // the temporary tunnel; Identity.TunnelID names its carrier
	AccessMode                           string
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

type DataCarrierLeaseRegistryConfig struct {
	BaseDomain   string
	ProcessEpoch string
	// HostRoute names the route id a public hostname the registry holds no route for is admitted on:
	// a self-hosted edge publishes a temporary tunnel under the account's own domain while its carrier attaches
	// under the platform name. Empty when the host is not admitted.
	HostRoute func(host string) string
	// AliasHosts lists the public hostnames HostRoute admits (an alias of a temporary tunnel, held under the route's name):
	// HeldHosts announces each one whose route has a live carrier here, like the route's own name.
	AliasHosts func() []string
}

type DataCarrierLeaseRegistry struct {
	baseDomain   string
	processEpoch string
	hostRoute    func(host string) string
	aliasHosts   func() []string
	done         chan struct{}
	closeOnce    sync.Once
	mu           sync.RWMutex
	closed       bool
	byRoute      map[string]*dataCarrierLeaseRouteEntry
	byHost       map[string]*dataCarrierLeaseRouteEntry
	// standby holds the routes newer carriers of the same machine replaced (worker handovers), by route
	// id, oldest first: their open streams finish (a browser terminal held through two updates is on the
	// one two back) and a failed request may retry on the newest.
	standby map[string][]*dataCarrierLeaseRouteEntry
	// lost records hosts whose only carrier just ended, so a request holds for the re-attach.
	lost lostCarriers
}

type dataCarrierLeaseRouteEntry struct {
	route DataCarrierLeaseRoute
	host  string
	done  chan struct{}
	once  sync.Once
}

func (e *dataCarrierLeaseRouteEntry) close() {
	if e == nil {
		return
	}
	e.once.Do(func() { close(e.done) })
}

func NewDataCarrierLeaseRegistry(config DataCarrierLeaseRegistryConfig) (*DataCarrierLeaseRegistry, error) {
	baseDomain := normalizeLeaseCarrierHost(config.BaseDomain)
	if config.BaseDomain != "" && !validLeaseCarrierDomain(baseDomain) {
		return nil, ErrDataCarrierLeaseRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(config.ProcessEpoch) != nil {
		return nil, ErrDataCarrierLeaseRegistryInvalid
	}
	return &DataCarrierLeaseRegistry{
		baseDomain: baseDomain, processEpoch: config.ProcessEpoch, hostRoute: config.HostRoute, aliasHosts: config.AliasHosts,
		done: make(chan struct{}), byRoute: make(map[string]*dataCarrierLeaseRouteEntry),
		byHost: make(map[string]*dataCarrierLeaseRouteEntry), standby: make(map[string][]*dataCarrierLeaseRouteEntry),
	}, nil
}

// Attach publishes an authenticated route only after validating that the
// server identity, route identity, generation, and host are consistent. A
// newer config generation or process generation replaces an older entry; a
// stale server can never remove that replacement through its Done callback.
func (r *DataCarrierLeaseRegistry) Attach(route DataCarrierLeaseRoute) error {
	if r == nil {
		return ErrDataCarrierLeaseRegistryInvalid
	}
	validated, err := r.validateRoute(route)
	if err != nil {
		return err
	}
	entry := &dataCarrierLeaseRouteEntry{route: validated, host: normalizeLeaseCarrierHost(validated.Hostname), done: make(chan struct{})}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrDataCarrierLeaseRegistryClosed
	}
	old := r.byRoute[validated.RouteID]
	for _, standby := range r.standby[validated.RouteID] {
		// A standby's carrier re-reads its held admission, whose hold sets its own expiry.
		previous := standby.route
		previous.ExpiresAt = validated.ExpiresAt
		if old != nil && sameDataCarrierLeaseRoute(previous, validated) {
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
		if sameDataCarrierLeaseRoute(previous, validated) {
			old.route.ExpiresAt = validated.ExpiresAt
			r.mu.Unlock()
			return nil
		}
		if !newerDataCarrierLeaseRoute(old.route, validated) && !redialedDataCarrierLeaseRoute(old.route, validated) {
			r.mu.Unlock()
			return ErrDataCarrierLeaseRegistryStale
		}
	}
	if occupied := r.byHost[entry.host]; occupied != nil && occupied.route.RouteID != validated.RouteID {
		r.mu.Unlock()
		return ErrDataCarrierLeaseRegistryConflict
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
func (r *DataCarrierLeaseRegistry) AttachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil {
		return ErrDataCarrierLeaseRegistryInvalid
	}
	if err := admission.Validate(time.Now().UTC(), admission.EdgeNodeID); err != nil {
		return ErrDataCarrierLeaseRegistryInvalid
	}
	if server.Identity() != admission.Identity {
		return ErrDataCarrierLeaseRegistryStale
	}
	return r.Attach(DataCarrierLeaseRoute{
		RouteID: admission.RouteID, Hostname: admission.Hostname, Kind: admission.RouteKind,
		Revision: admission.RouteRevision, Identity: admission.Identity, Server: server,
		TunnelID:                             admission.TunnelID,
		AccessMode:                           admission.AccessMode,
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

func (r *DataCarrierLeaseRegistry) validateRoute(route DataCarrierLeaseRoute) (DataCarrierLeaseRoute, error) {
	leased := route.Kind == runtimewire.TunnelRouteKind
	if route.Server == nil || connectorprotocol.ValidateIdentifier(route.RouteID) != nil || route.Revision == 0 || !leased && route.Kind != runtimewire.RouteKind {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	if leased && route.AccessMode != datacarrier.AccessPublic && route.AccessMode != datacarrier.AccessPrivate && route.AccessMode != datacarrier.AccessTeam ||
		!leased && (route.AccessMode != "" || route.AttachmentGeneration == 0) {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(route.EdgeProcessEpoch) != nil || route.EdgeProcessEpoch != r.processEpoch {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	host := normalizeLeaseCarrierHost(route.Hostname)
	if !validLeaseCarrierHost(host) || r.baseDomain != "" && !leaseHostInBaseDomain(host, r.baseDomain) {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	identity := route.Server.Identity()
	if err := identity.Validate(); err != nil {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	if route.Identity != (datacarrier.Identity{}) && route.Identity != identity {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	route.Hostname = host
	route.Identity = identity
	// A temporary tunnel's route has no session of its own: the agent's runtime carrier and the server's assignment
	// generation fence it.
	if leased && route.AttachmentGeneration != 0 && (connectorprotocol.ValidateIdentifier(route.TunnelID) != nil || route.ConfigContentHash == "" || route.Endpoint == "" || !route.ExpiresAt.After(time.Now().UTC()) ||
		route.MachineIdentityPublicKey == "" || route.MachineIdentityThumbprint == "") {
		return DataCarrierLeaseRoute{}, ErrDataCarrierLeaseRegistryInvalid
	}
	return route, nil
}

func (r *DataCarrierLeaseRegistry) watchEntry(entry *dataCarrierLeaseRouteEntry) {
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

func (r *DataCarrierLeaseRegistry) detachEntry(entry *dataCarrierLeaseRouteEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeStandbyLocked(entry.route.RouteID, func(standby *dataCarrierLeaseRouteEntry) bool { return standby == entry })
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
func (r *DataCarrierLeaseRegistry) Detach(routeID string, identity datacarrier.Identity, revision uint64) error {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil || revision == 0 {
		return ErrDataCarrierLeaseRegistryInvalid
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
		if r.removeStandbyLocked(routeID, func(standby *dataCarrierLeaseRouteEntry) bool {
			return standby.route.Revision == revision && standby.route.Identity == identity
		}) || entry == nil {
			return nil
		}
		return ErrDataCarrierLeaseRegistryStale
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
func (r *DataCarrierLeaseRegistry) DetachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil || connectorprotocol.ValidateIdentifier(admission.RouteID) != nil || admission.AttachmentGeneration == 0 {
		return ErrDataCarrierLeaseRegistryInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	matches := func(route DataCarrierLeaseRoute) bool {
		return route.Server == server && route.AttachmentGeneration == admission.AttachmentGeneration && route.Identity == admission.Identity && route.Revision == admission.RouteRevision && route.EdgeProcessEpoch == admission.EdgeProcessEpoch
	}
	entry := r.byRoute[admission.RouteID]
	if entry == nil || !matches(entry.route) {
		if r.removeStandbyLocked(admission.RouteID, func(standby *dataCarrierLeaseRouteEntry) bool { return matches(standby.route) }) || entry == nil {
			return nil
		}
		return ErrDataCarrierLeaseRegistryStale
	}
	r.dropStandbyLocked(admission.RouteID)
	delete(r.byRoute, admission.RouteID)
	delete(r.byHost, entry.host)
	entry.close()
	if serverDone(entry.route.Server) {
		r.lost.mark(entry.host) // the carrier closed (not a withdrawal); the machine re-dials
	}
	return nil
}

func (r *DataCarrierLeaseRegistry) acquire(host string) (DataCarrierLeaseRoute, <-chan struct{}, bool) {
	if r == nil {
		return DataCarrierLeaseRoute{}, nil, false
	}
	normalized := normalizeLeaseCarrierHost(host)
	r.mu.RLock()
	entry, ok := r.lookupHostLocked(normalized)
	if !ok {
		r.mu.RUnlock()
		return DataCarrierLeaseRoute{}, nil, false
	}
	value, done := entry.route, entry.done
	value.Hostname = normalized
	r.mu.RUnlock()
	return value, done, true
}

// HeldHosts lists the hostnames whose carrier is attached here and still live: what this node serves, which a node
// mesh announces to its peers (a visitor who reaches another node is forwarded here). A temporary tunnel alias the server
// admitted on a route with a live carrier here is held exactly like the route's own name.
func (r *DataCarrierLeaseRegistry) HeldHosts() []string {
	if r == nil {
		return nil
	}
	var aliases []string
	if r.aliasHosts != nil {
		aliases = r.aliasHosts()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	hosts := make([]string, 0, len(r.byHost))
	for host, entry := range r.byHost {
		if heldLeaseEntry(entry) {
			hosts = append(hosts, host)
		}
	}
	for _, alias := range aliases {
		host := normalizeLeaseCarrierHost(alias)
		if r.byHost[host] != nil || nodemesh.ValidKey(host) != nil {
			continue // its own name (counted above) or one the wire cannot carry
		}
		if entry, ok := r.lookupHostLocked(host); ok && heldLeaseEntry(entry) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// Moved reports whether host's carrier here only finishes what it serves: its machine moved to other edges.
func (r *DataCarrierLeaseRegistry) Moved(host string) bool {
	route, ok := r.Lookup(host)
	return ok && route.Server.Moved()
}

func heldLeaseEntry(entry *dataCarrierLeaseRouteEntry) bool {
	route := entry.route
	if route.Server == nil || route.Server.Moved() || route.Kind != runtimewire.TunnelRouteKind && route.Kind != runtimewire.RouteKind {
		return false
	}
	select {
	case <-route.Server.Done():
		return false
	default:
		return true
	}
}

func (r *DataCarrierLeaseRegistry) Lookup(host string) (DataCarrierLeaseRoute, bool) {
	if r == nil {
		return DataCarrierLeaseRoute{}, false
	}
	normalized := normalizeLeaseCarrierHost(host)
	r.mu.RLock()
	entry, ok := r.lookupHostLocked(normalized)
	if !ok {
		r.mu.RUnlock()
		return DataCarrierLeaseRoute{}, false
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
func (r *DataCarrierLeaseRegistry) RouteState(host string) (string, string, string, bool) {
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

func (r *DataCarrierLeaseRegistry) Route(routeID string) (DataCarrierLeaseRoute, bool) {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil {
		return DataCarrierLeaseRoute{}, false
	}
	r.mu.RLock()
	entry, ok := r.byRoute[routeID]
	if !ok {
		r.mu.RUnlock()
		return DataCarrierLeaseRoute{}, false
	}
	route := entry.route
	r.mu.RUnlock()
	return route, true
}

func (r *DataCarrierLeaseRegistry) Len() int {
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
func (r *DataCarrierLeaseRegistry) Snapshot() []DataCarrierLeaseRoute {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	result := make([]DataCarrierLeaseRoute, 0, len(r.byRoute))
	for _, entry := range r.byRoute {
		result = append(result, entry.route)
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool {
		return result[i].RouteID < result[j].RouteID
	})
	return result
}

func (r *DataCarrierLeaseRegistry) Done() <-chan struct{} {
	if r == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return r.done
}

func (r *DataCarrierLeaseRegistry) Close() error {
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
		r.standby = make(map[string][]*dataCarrierLeaseRouteEntry)
		r.byRoute = make(map[string]*dataCarrierLeaseRouteEntry)
		r.byHost = make(map[string]*dataCarrierLeaseRouteEntry)
		r.mu.Unlock()
		close(r.done)
	})
	return nil
}

func sameDataCarrierLeaseRoute(left, right DataCarrierLeaseRoute) bool {
	return left.RouteID == right.RouteID && left.Hostname == right.Hostname && left.Kind == right.Kind && left.Revision == right.Revision && left.Identity == right.Identity && left.Server == right.Server && left.TunnelID == right.TunnelID && left.AccessMode == right.AccessMode && left.EdgeNodeID == right.EdgeNodeID && left.EdgeProcessEpoch == right.EdgeProcessEpoch && left.AttachmentGeneration == right.AttachmentGeneration && left.ConfigContentHash == right.ConfigContentHash && left.Endpoint == right.Endpoint && left.ExpiresAt.Equal(right.ExpiresAt) && left.MachineIdentityPublicKey == right.MachineIdentityPublicKey && left.MachineIdentityThumbprint == right.MachineIdentityThumbprint
}

// redialedDataCarrierLeaseRoute is the same registration (route, session, generations) arriving on another
// live connection of the same host session: a redial during an edge handover. It is not stale; the newer
// connection replaces the older one, which stays as a standby while its streams finish (retireLocked).
// Refusing it logged a route attach refusal for a route that kept serving (2026-11-12, gate .8).
func redialedDataCarrierLeaseRoute(old, next DataCarrierLeaseRoute) bool {
	if next.Server == nil || next.Server == old.Server {
		return false
	}
	select {
	case <-next.Server.Done():
		return false
	default:
	}
	next.Server, next.ExpiresAt = old.Server, old.ExpiresAt
	return sameDataCarrierLeaseRoute(old, next)
}

func newerDataCarrierLeaseRoute(old, next DataCarrierLeaseRoute) bool {
	if next.RouteID != old.RouteID || next.Hostname != old.Hostname || next.Kind != old.Kind ||
		next.Identity.AccountID != old.Identity.AccountID || next.Identity.HostID != old.Identity.HostID ||
		next.Identity.TunnelID != old.Identity.TunnelID || next.Identity.ConnectorID != old.Identity.ConnectorID || next.TunnelID != old.TunnelID || next.AccessMode != old.AccessMode || next.EdgeNodeID != old.EdgeNodeID {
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

func normalizeLeaseCarrierHost(value string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.TrimSuffix(host, ".")
}

func validLeaseCarrierDomain(value string) bool {
	return validLeaseCarrierHost(value)
}

func validLeaseCarrierHost(value string) bool {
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

func leaseHostInBaseDomain(host, base string) bool {
	suffix := "." + base
	prefix, ok := strings.CutSuffix(host, suffix)
	return ok && prefix != "" && !strings.Contains(prefix, ".")
}

// DataCarrierLeaseTransport speaks HTTP directly over an authenticated
// edge Server. It is a streaming RoundTripper: request and response bodies
// stay on the carrier stream and cancellation closes the stream immediately.
type DataCarrierLeaseTransport struct {
	registry         *DataCarrierLeaseRegistry
	openWait         time.Duration
	firstByteWait    time.Duration
	ingressRegistry  *DataCarrierRouteRegistry
	publicAuthority  func(context.Context, DataCarrierLeaseRoute) (connectorprotocol.IngressDecision, error)
	privateAuthority func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
}

type DataCarrierLeaseTransportConfig struct {
	Registry          *DataCarrierLeaseRegistry
	StreamOpenTimeout time.Duration
	// ResponseHeaderTimeout bounds the app's time to first byte; zero is originFirstByteTimeout.
	ResponseHeaderTimeout time.Duration
	IngressRegistry       *DataCarrierRouteRegistry
	PublicAuthority       func(context.Context, DataCarrierLeaseRoute) (connectorprotocol.IngressDecision, error)
	PrivateAuthority      func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
}

func NewDataCarrierLeaseTransport(config DataCarrierLeaseTransportConfig) (*DataCarrierLeaseTransport, error) {
	if config.Registry == nil {
		return nil, ErrDataCarrierLeaseRegistryInvalid
	}
	if config.StreamOpenTimeout == 0 {
		config.StreamOpenTimeout = dataCarrierLeaseDefaultOpenTimeout
	}
	if config.ResponseHeaderTimeout == 0 {
		config.ResponseHeaderTimeout = originFirstByteTimeout
	}
	if config.StreamOpenTimeout <= 0 || config.StreamOpenTimeout > time.Minute || config.ResponseHeaderTimeout < 0 {
		return nil, ErrDataCarrierLeaseRegistryInvalid
	}
	return &DataCarrierLeaseTransport{registry: config.Registry, openWait: config.StreamOpenTimeout, firstByteWait: config.ResponseHeaderTimeout, ingressRegistry: config.IngressRegistry, publicAuthority: config.PublicAuthority, privateAuthority: config.PrivateAuthority}, nil
}

func (t *DataCarrierLeaseTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.registry == nil || request == nil || request.URL == nil {
		return nil, ErrDataCarrierLeaseTransport
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	host := request.Host
	if host == "" {
		host = request.URL.Host
	}
	candidates := t.registry.candidates(host)
	if len(candidates) == 0 && t.registry.lost.recent(normalizeLeaseCarrierHost(host)) {
		// The route's carrier just ended; hold for the machine's re-attach instead of an instant 503.
		awaitCarrier(request.Context(), carrierReattachWait, func() bool {
			candidates = t.registry.candidates(host)
			return len(candidates) > 0
		})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: route is not ready", ErrDataCarrierLeaseRegistryUnavailable)
	}
	return t.roundTripCandidates(request, host, candidates)
}

// roundTripRoute sends request over one carrier of its route. sent reports whether request bytes
// may have reached the host; last lets it use a carrier whose host is draining.
func (t *DataCarrierLeaseTransport) roundTripRoute(request *http.Request, host string, route DataCarrierLeaseRoute, revoked <-chan struct{}, last bool) (_ *http.Response, sent bool, _ error) {
	decision, browser := request.Context().Value(browserDecisionKey{}).(connectorprotocol.IngressDecision)
	privateRequest, private := request.Context().Value(privateAccessRequestContextKey{}).(connectorprotocol.PrivateAccessRequest)
	if private && (route.AccessMode != "private" || privateRequest.Validate(time.Time{}) != nil || !privateAccessRouteMatches(privateRequest, leaseRouteMatch(route))) {
		return nil, sent, ErrDataCarrierLeaseTransport
	}
	restricted := route.AccessMode == "private" || route.AccessMode == "team"
	if restricted && !private && (!browser || decision.Binding.Audience != route.AccessMode || decision.Binding.PublicationID != route.TunnelID || decision.Binding.Hostname != route.Hostname || decision.Binding.RouteGeneration < route.Revision) {
		return nil, sent, ErrDataCarrierLeaseTransport
	}
	if !restricted && (browser || private) || browser && private {
		return nil, sent, ErrDataCarrierLeaseTransport
	}
	lease, err := runtimeadmission.Admit(request.Context(), time.Time{}, revoked)
	if err != nil {
		return nil, sent, err
	}
	lifetimeContext := lease.Context()
	lifetimeCancel := context.CancelFunc(lease.Close)

	openContext, cancelOpen := context.WithTimeout(lifetimeContext, t.openWait)
	open := connectorprotocol.StreamOpen{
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
		Kind:              leaseStreamKind(request),
		SupportReference:  requestSupportReference(request),
	}
	if restricted && !private {
		open.Kind = "http_browser"
		if decision.Revalidate(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopLeaseStreamLifetime(lifetimeCancel)
			return nil, sent, ErrDataCarrierLeaseTransport
		}
		// The carrier registry independently checks the exact local admission.
		// Supply its bounded metadata only after validating current browser
		// authority; the target still verifies the full decision on the stream.
		openContext = datacarrier.WithPrivateAccessDecision(openContext, datacarrier.PrivateAccessDecision{
			Allowed: true, ExpiresAt: decision.ExpiresAt,
			ResourceID: route.TunnelID, RouteID: route.RouteID,
			CarrierSessionID: route.Identity.SessionID, RouteGeneration: route.Revision,
			ProcessGeneration: route.Identity.ProcessGeneration, ConfigGeneration: route.Identity.Generation,
			Protocol: "http",
		})
	}
	if private {
		var ok bool
		decision, ok = request.Context().Value(privateIngressDecisionKey{}).(connectorprotocol.IngressDecision)
		if ok && decision.NativeAuthorization != nil && decision.NativeAuthorization.Request == privateRequest && t.privateAuthority != nil {
			var err error
			decision, err = t.privateAuthority(openContext, decision)
			if err != nil {
				cancelOpen()
				stopLeaseStreamLifetime(lifetimeCancel)
				return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, err)
			}
		}
		if !ok || decision.NativeAuthorization == nil || decision.NativeAuthorization.Request != privateRequest || decision.Binding.PublicationID != route.TunnelID || decision.Revalidate(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopLeaseStreamLifetime(lifetimeCancel)
			return nil, sent, ErrDataCarrierLeaseTransport
		}
		openContext = datacarrier.WithPrivateAccessDecision(openContext, datacarrier.PrivateAccessDecision{Allowed: true, ExpiresAt: decision.ExpiresAt, ResourceID: privateRequest.ResourceID, RouteID: privateRequest.RouteID, CarrierSessionID: privateRequest.CarrierSessionID, RouteGeneration: privateRequest.RouteGeneration, ProcessGeneration: privateRequest.ProcessGeneration, ConfigGeneration: privateRequest.ConfigGeneration, Protocol: privateRequest.Protocol})
	}
	if !restricted && t.publicAuthority != nil {
		var err error
		decision, err = t.publicAuthority(openContext, route)
		if err != nil || decision.Binding.PublicationID != route.TunnelID || decision.Binding.Hostname != route.Hostname || decision.Binding.RouteGeneration < route.Revision || decision.Binding.Audience != "public" || decision.Authorize(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopLeaseStreamLifetime(lifetimeCancel)
			return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, err)
		}
	}
	var ingressLease *IngressLease
	if (browser || private || !restricted && t.publicAuthority != nil) && t.ingressRegistry != nil {
		var err error
		if private {
			ingressLease, err = t.ingressRegistry.AcquireAdmittedIngress(openContext, decision)
		} else {
			ingressLease, err = t.ingressRegistry.AcquireIngress(openContext, decision)
		}
		if err != nil {
			cancelOpen()
			stopLeaseStreamLifetime(lifetimeCancel)
			return nil, sent, err
		}
		defer func() {
			if ingressLease != nil {
				ingressLease.Release()
			}
		}()
	}
	openStream := route.Server.OpenStreamWithLifetime
	if last {
		openStream = route.Server.OpenLastResortStream
	}
	stream, err := openStream(openContext, lifetimeContext, open)
	cancelOpen()
	if err != nil {
		stopLeaseStreamLifetime(lifetimeCancel)
		if t.routeReplaced(request, host, route) {
			return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, errLeaseRouteReplaced, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, sent, err
		}
		return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, err)
	}
	if restricted && !private {
		if err := connectorprotocol.WriteIngressDecision(stream, decision, time.Now().UTC()); err != nil {
			_ = stream.Close()
			stopLeaseStreamLifetime(lifetimeCancel)
			return nil, sent, err
		}
	}
	var application io.ReadWriteCloser = stream
	if ingressLease != nil {
		application = ingressLease.Wrap(lifetimeContext, stream)
		ingressLease = nil
	}
	// A runtime stream (the console's browser terminal) is carried as it is: it is neither counted against the edge allowance nor
	// slowed down. Terminal traffic is tiny and a slowed terminal is a broken product.
	out := request.Clone(request.Context())
	originalBody := out.Body
	var closeRequestOnce sync.Once
	var closeRequestErr error
	closeRequestBody := func() error {
		closeRequestOnce.Do(func() {
			if originalBody != nil {
				closeRequestErr = originalBody.Close()
			}
		})
		return closeRequestErr
	}
	var upload *requestUploadBody
	if originalBody != nil {
		upload = &requestUploadBody{body: originalBody, closeBody: closeRequestBody}
		out.Body = upload
	}
	stopCancel := context.AfterFunc(lease.Context(), func() { _ = closeRequestBody(); _ = application.Close() })
	out.RequestURI = ""
	out.URL.Scheme = ""
	out.URL.Host = ""
	out.Host = route.Hostname
	headerContext, cancelHeader := context.WithCancel(request.Context())
	headerWait := &responseHeaderWait{timeout: t.firstByteWait, cancel: cancelHeader}
	if request.Body == nil || request.Body == http.NoBody {
		headerWait.start()
	}
	writeDone := make(chan error, 1)
	sent = true
	go func() {
		writeErr := upload.preserve(out.Write(application))
		// The origin cannot answer a large upload before it has the whole body,
		// so the response-header budget starts when the request is written.
		headerWait.start()
		if closeErr := closeRequestBody(); closeErr != nil && !expectedPrivateStreamClose(closeErr) {
			writeErr = errors.Join(writeErr, closeErr)
		}
		if writeErr != nil {
			_ = application.Close()
		}
		writeDone <- writeErr
	}()
	stopHeader := context.AfterFunc(headerContext, func() { _ = application.Close() })
	headerReader := &boundedLeaseResponseHeaderReader{reader: application, maximum: dataCarrierLeaseMaxResponseHeader}
	responseReader := bufio.NewReader(headerReader)
	response, err := readFinalHTTPResponse(responseReader, out)
	headerTimedOut := headerWait.finish()
	stopHeader()
	cancelHeader()
	if err != nil {
		stopCancel()
		stopLeaseStreamLifetime(lifetimeCancel)
		_ = application.Close()
		requestCloseErr := closeRequestBody()
		writeErr := <-writeDone
		if t.routeReplaced(request, host, route) {
			return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, errLeaseRouteReplaced, err, writeErr, requestCloseErr)
		}
		if headerTimedOut {
			return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, err, &dataCarrierLeaseResponseHeaderTimeoutError{timeout: t.firstByteWait}, writeErr, requestCloseErr)
		}
		return nil, sent, errors.Join(ErrDataCarrierLeaseTransport, err, request.Context().Err(), writeErr, requestCloseErr)
	}
	response.Request = request
	if response.StatusCode == http.StatusSwitchingProtocols {
		// ReverseProxy bridges upgraded connections only when the response body
		// is writable. Keep the buffered reader for bytes arriving with the 101.
		response.Body = &dataCarrierRouteUpgradeBody{reader: responseReader, stream: application, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: lifetimeCancel}
	} else {
		response.Body = &dataCarrierLeaseResponseBody{body: response.Body, stream: application, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: lifetimeCancel}
	}
	return response, true, nil
}

func leaseStreamKind(request *http.Request) string {
	if request != nil && strings.EqualFold(strings.TrimSpace(request.Header.Get("Upgrade")), "websocket") {
		return "websocket"
	}
	if request != nil && strings.HasPrefix(strings.ToLower(request.Header.Get("Content-Type")), "application/grpc") {
		return "grpc"
	}
	return "https"
}

type dataCarrierLeaseResponseBody struct {
	body             io.ReadCloser
	stream           io.Closer
	stopCancel       func() bool
	writeDone        <-chan error
	closeRequestBody func() error
	lifetimeCancel   context.CancelFunc
	once             sync.Once
	err              error
}

func (b *dataCarrierLeaseResponseBody) Read(payload []byte) (int, error) {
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

func (b *dataCarrierLeaseResponseBody) Close() error {
	if b == nil {
		return nil
	}
	b.once.Do(func() {
		stopLeaseStreamLifetime(b.lifetimeCancel)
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

func stopLeaseStreamLifetime(cancel context.CancelFunc) {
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
func (t *DataCarrierLeaseTransport) routeReplaced(request *http.Request, host string, route DataCarrierLeaseRoute) bool {
	current, _, ready := t.registry.acquire(host)
	return request.Context().Err() == nil && ready && current.RouteID == route.RouteID &&
		(current.Server != route.Server || current.Revision != route.Revision)
}
