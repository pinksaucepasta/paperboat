package edgehttp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	yamux "github.com/libp2p/go-yamux/v5"
	runtimeadmission "github.com/pinksaucepasta/paperboat/shared/admission"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

var (
	ErrDataCarrierPreviewRegistryInvalid       = errors.New("invalid data-carrier preview registry entry")
	ErrDataCarrierPreviewRegistryClosed        = errors.New("data-carrier preview registry is closed")
	ErrDataCarrierPreviewRegistryConflict      = errors.New("data-carrier preview route conflicts with an existing route")
	ErrDataCarrierPreviewRegistryStale         = errors.New("stale data-carrier preview route registration")
	ErrDataCarrierPreviewRegistryUnavailable   = errors.New("data-carrier preview carrier unavailable")
	ErrDataCarrierPreviewTransport             = errors.New("data-carrier preview transport failed")
	ErrDataCarrierPreviewResponseHeaderTimeout = errors.New("data-carrier preview response headers timed out")
)

const (
	dataCarrierPreviewRouteKind          = "preview_public_https_wss"
	dataCarrierPreviewPrivateRouteKind   = "preview_private_https_wss"
	dataCarrierPreviewDefaultOpenTimeout = 10 * time.Second
	// originFirstByteTimeout is how long the app may take to start its response once it has the
	// whole request (Cloudflare's 100 s). It is not the control-plane timeout: report exports and
	// non-streaming AI calls run for tens of seconds.
	originFirstByteTimeout              = 100 * time.Second
	dataCarrierPreviewMaxResponseHeader = 64 << 10
)

var errPreviewRouteReplaced = errors.New("preview carrier route replaced before response headers")

// DataCarrierPreviewRoute describes one ready canonical preview route bound to
// one authenticated edge carrier. Identity is copied from Server when the
// route is attached and is never accepted as a mutable authorization token.
type DataCarrierPreviewRoute struct {
	RouteID                              string
	Hostname                             string
	Kind                                 string
	Revision                             uint64
	Identity                             datacarrier.Identity
	Server                               *datacarrier.Server
	PreviewID                            string
	OperationID                          string
	OwnerMachineID                       string
	OwnerSessionID                       string
	AccessMode                           string
	EdgeNodeID                           string
	EdgeProcessEpoch                     string
	EdgeCarrierServerSPKISHA256          string
	EdgeCarrierServerCertificateChainPEM string
	LeaseGeneration                      uint64
	AttachmentGeneration                 uint64
	ConfigContentHash                    string
	Endpoint                             string
	ExpiresAt                            time.Time
	MachineIdentityPublicKey             string
	MachineIdentityThumbprint            string
	// EndpointRoute marks an endpoint route on an agent's runtime carrier (PLAN 3a). The runtime
	// carrier worker owns it; the preview carrier worker never detaches it.
	EndpointRoute bool
}

type DataCarrierPreviewRegistryConfig struct {
	BaseDomain   string
	ProcessEpoch string
	// HostRoute names the route id a public hostname the registry holds no route for is admitted on:
	// a self-hosted edge publishes a preview under the account's own domain while its carrier attaches
	// under the platform name. Empty when the host is not admitted.
	HostRoute func(host string) string
	// AliasHosts lists the public hostnames HostRoute admits (an alias of a preview, held under the route's name):
	// HeldHosts announces each one whose route has a live carrier here, like the route's own name.
	AliasHosts func() []string
}

type DataCarrierPreviewRegistry struct {
	baseDomain   string
	processEpoch string
	hostRoute    func(host string) string
	aliasHosts   func() []string
	done         chan struct{}
	closeOnce    sync.Once
	mu           sync.RWMutex
	closed       bool
	byRoute      map[string]*dataCarrierPreviewRouteEntry
	byHost       map[string]*dataCarrierPreviewRouteEntry
	// standby holds the routes newer carriers of the same machine replaced (worker handovers), by route
	// id, oldest first: their open streams finish (a browser terminal held through two updates is on the
	// one two back) and a failed request may retry on the newest.
	standby map[string][]*dataCarrierPreviewRouteEntry
	// lost records hosts whose only carrier just ended, so a request holds for the re-attach.
	lost lostCarriers
}

type dataCarrierPreviewRouteEntry struct {
	route DataCarrierPreviewRoute
	host  string
	done  chan struct{}
	once  sync.Once
	// draining marks a replaced preview carrier kept only for its open streams: never a candidate, never promoted.
	draining bool
}

func (e *dataCarrierPreviewRouteEntry) close() {
	if e == nil {
		return
	}
	e.once.Do(func() { close(e.done) })
}

func NewDataCarrierPreviewRegistry(config DataCarrierPreviewRegistryConfig) (*DataCarrierPreviewRegistry, error) {
	baseDomain := normalizePreviewCarrierHost(config.BaseDomain)
	if config.BaseDomain != "" && !validPreviewCarrierDomain(baseDomain) {
		return nil, ErrDataCarrierPreviewRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(config.ProcessEpoch) != nil {
		return nil, ErrDataCarrierPreviewRegistryInvalid
	}
	return &DataCarrierPreviewRegistry{
		baseDomain: baseDomain, processEpoch: config.ProcessEpoch, hostRoute: config.HostRoute, aliasHosts: config.AliasHosts,
		done: make(chan struct{}), byRoute: make(map[string]*dataCarrierPreviewRouteEntry),
		byHost: make(map[string]*dataCarrierPreviewRouteEntry), standby: make(map[string][]*dataCarrierPreviewRouteEntry),
	}, nil
}

// Attach publishes an authenticated route only after validating that the
// server identity, route identity, generation, and host are consistent. A
// newer config generation or process generation replaces an older entry; a
// stale server can never remove that replacement through its Done callback.
func (r *DataCarrierPreviewRegistry) Attach(route DataCarrierPreviewRoute) error {
	if r == nil {
		return ErrDataCarrierPreviewRegistryInvalid
	}
	validated, err := r.validateRoute(route)
	if err != nil {
		return err
	}
	entry := &dataCarrierPreviewRouteEntry{route: validated, host: normalizePreviewCarrierHost(validated.Hostname), done: make(chan struct{})}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrDataCarrierPreviewRegistryClosed
	}
	old := r.byRoute[validated.RouteID]
	for _, standby := range r.standby[validated.RouteID] {
		if standby.draining && standby.route.Server == validated.Server {
			r.mu.Unlock()
			return ErrDataCarrierPreviewRegistryStale // a draining carrier is never put back in service
		}
		// A standby's carrier re-reads its held admission, whose hold sets its own expiry.
		previous := standby.route
		previous.ExpiresAt = validated.ExpiresAt
		if old != nil && sameDataCarrierPreviewRoute(previous, validated) {
			standby.route.ExpiresAt = validated.ExpiresAt
			r.mu.Unlock()
			return nil
		}
	}
	if old != nil {
		// A renewed runtime lease updates only its deadline. Preserve the entry
		// and active streams; renewal is not an attachment replacement.
		previous := old.route
		previous.ExpiresAt = validated.ExpiresAt
		if (validated.Kind == runtimewire.RouteKind || validated.EndpointRoute) && sameDataCarrierPreviewRoute(previous, validated) {
			old.route.ExpiresAt = validated.ExpiresAt
			r.mu.Unlock()
			return nil
		}
		if sameDataCarrierPreviewRoute(old.route, validated) {
			r.mu.Unlock()
			return nil
		}
		if !newerDataCarrierPreviewRoute(old.route, validated) && !redialedDataCarrierPreviewRoute(old.route, validated) {
			r.mu.Unlock()
			return ErrDataCarrierPreviewRegistryStale
		}
	}
	if occupied := r.byHost[entry.host]; occupied != nil && occupied.route.RouteID != validated.RouteID {
		r.mu.Unlock()
		return ErrDataCarrierPreviewRegistryConflict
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
func (r *DataCarrierPreviewRegistry) AttachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil {
		return ErrDataCarrierPreviewRegistryInvalid
	}
	if err := admission.Validate(time.Now().UTC(), admission.EdgeNodeID); err != nil {
		return ErrDataCarrierPreviewRegistryInvalid
	}
	if server.Identity() != admission.Identity {
		return ErrDataCarrierPreviewRegistryStale
	}
	return r.Attach(DataCarrierPreviewRoute{
		RouteID: admission.RouteID, Hostname: admission.Hostname, Kind: admission.RouteKind,
		Revision: admission.RouteRevision, Identity: admission.Identity, Server: server,
		PreviewID: admission.PreviewID, OperationID: admission.OperationID,
		OwnerMachineID: admission.OwnerMachineID, OwnerSessionID: admission.OwnerSessionID,
		AccessMode:                           admission.AccessMode,
		EdgeNodeID:                           admission.EdgeNodeID,
		EdgeProcessEpoch:                     admission.EdgeProcessEpoch,
		EdgeCarrierServerSPKISHA256:          admission.EdgeCarrierServerSPKISHA256,
		EdgeCarrierServerCertificateChainPEM: admission.EdgeCarrierServerCertificateChainPEM,
		LeaseGeneration:                      admission.LeaseGeneration, AttachmentGeneration: admission.AttachmentGeneration,
		ConfigContentHash: admission.ConfigContentHash, Endpoint: admission.Endpoint,
		ExpiresAt: admission.ExpiresAt, MachineIdentityPublicKey: admission.MachineIdentityPublicKey,
		MachineIdentityThumbprint: admission.MachineIdentityThumbprint, EndpointRoute: admission.EndpointRoute(),
	})
}

func (r *DataCarrierPreviewRegistry) validateRoute(route DataCarrierPreviewRoute) (DataCarrierPreviewRoute, error) {
	if route.Server == nil || connectorprotocol.ValidateIdentifier(route.RouteID) != nil || route.Revision == 0 || route.Kind != dataCarrierPreviewRouteKind && route.Kind != dataCarrierPreviewPrivateRouteKind && route.Kind != runtimewire.RouteKind {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.Kind == dataCarrierPreviewPrivateRouteKind && route.AccessMode != "private" && route.AccessMode != "team" || route.Kind == dataCarrierPreviewRouteKind && route.AccessMode != "" && route.AccessMode != "public" {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.Kind == runtimewire.RouteKind && (route.AccessMode != "" || route.AttachmentGeneration == 0) {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.AccessMode == "" && route.Kind != runtimewire.RouteKind {
		if route.Kind == dataCarrierPreviewPrivateRouteKind {
			return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
		}
		route.AccessMode = "public"
	}
	if route.Kind != runtimewire.RouteKind && route.AccessMode != "public" && route.AccessMode != "private" && route.AccessMode != "team" {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.Kind != dataCarrierPreviewRouteKind && route.Kind != dataCarrierPreviewPrivateRouteKind && route.Kind != runtimewire.RouteKind {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if connectorprotocol.ValidateOpaqueEpoch(route.EdgeProcessEpoch) != nil || route.EdgeProcessEpoch != r.processEpoch {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	host := normalizePreviewCarrierHost(route.Hostname)
	if !validPreviewCarrierHost(host) || r.baseDomain != "" && !previewHostInBaseDomain(host, r.baseDomain) {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	identity := route.Server.Identity()
	if err := identity.Validate(); err != nil {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.Identity != (datacarrier.Identity{}) && route.Identity != identity {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	route.Hostname = host
	route.Identity = identity
	if route.EndpointRoute && (route.Kind == runtimewire.RouteKind || route.AttachmentGeneration == 0 || route.OwnerMachineID != "" || route.OwnerSessionID != "" || route.LeaseGeneration != 0) {
		return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
	}
	if route.AttachmentGeneration != 0 && route.Kind != runtimewire.RouteKind {
		// An endpoint route has no preview owner session or lease generation: the agent's runtime
		// carrier and the server's assignment generation fence it.
		owner := route.EndpointRoute || connectorprotocol.ValidateIdentifier(route.OwnerMachineID) == nil && connectorprotocol.ValidateIdentifier(route.OwnerSessionID) == nil && route.OwnerMachineID == identity.HostID && route.LeaseGeneration != 0
		if connectorprotocol.ValidateIdentifier(route.OperationID) != nil || connectorprotocol.ValidateIdentifier(route.PreviewID) != nil || !owner || route.ConfigContentHash == "" || route.Endpoint == "" || route.ExpiresAt.IsZero() || !route.ExpiresAt.After(time.Now().UTC()) {
			return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
		}
		if route.MachineIdentityPublicKey == "" || route.MachineIdentityThumbprint == "" {
			return DataCarrierPreviewRoute{}, ErrDataCarrierPreviewRegistryInvalid
		}
	}
	return route, nil
}

func (r *DataCarrierPreviewRegistry) watchEntry(entry *dataCarrierPreviewRouteEntry) {
	defer safego.Report()
	if entry == nil || entry.route.Server == nil {
		return
	}
	// A host goaway (host_draining) is a re-attach in waiting: mark the route lost now, so a request
	// between the old carrier closing and the new one attaching holds for it.
	draining := entry.route.Server.Draining()
	for {
		select {
		case <-entry.route.Server.Done():
			r.detachEntry(entry)
			return
		case <-draining:
			draining = nil
			r.lost.mark(entry.host)
		case <-r.done:
			return
		}
	}
}

func (r *DataCarrierPreviewRegistry) detachEntry(entry *dataCarrierPreviewRouteEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeStandbyLocked(entry.route.RouteID, func(standby *dataCarrierPreviewRouteEntry) bool { return standby == entry })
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
func (r *DataCarrierPreviewRegistry) Detach(routeID string, identity datacarrier.Identity, revision uint64) error {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil || revision == 0 {
		return ErrDataCarrierPreviewRegistryInvalid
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
		// With no live entry left, a withdrawal also ends the draining carriers: nothing else serves the route.
		if r.removeStandbyLocked(routeID, func(standby *dataCarrierPreviewRouteEntry) bool {
			return standby.route.Revision == revision && standby.route.Identity == identity || entry == nil && standby.draining
		}) || entry == nil {
			return nil
		}
		return ErrDataCarrierPreviewRegistryStale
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
func (r *DataCarrierPreviewRegistry) DetachAdmission(admission datacarrier.ExpectedAdmission, server *datacarrier.Server) error {
	if r == nil || server == nil || connectorprotocol.ValidateIdentifier(admission.RouteID) != nil || (admission.RouteKind != runtimewire.RouteKind && connectorprotocol.ValidateIdentifier(admission.OperationID) != nil) || admission.AttachmentGeneration == 0 {
		return ErrDataCarrierPreviewRegistryInvalid
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	matches := func(route DataCarrierPreviewRoute) bool {
		return route.Server == server && route.OperationID == admission.OperationID && route.AttachmentGeneration == admission.AttachmentGeneration && route.Identity == admission.Identity && route.Revision == admission.RouteRevision && route.EdgeProcessEpoch == admission.EdgeProcessEpoch
	}
	entry := r.byRoute[admission.RouteID]
	if entry == nil || !matches(entry.route) {
		if r.removeStandbyLocked(admission.RouteID, func(standby *dataCarrierPreviewRouteEntry) bool { return matches(standby.route) }) || entry == nil {
			return nil
		}
		return ErrDataCarrierPreviewRegistryStale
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

func (r *DataCarrierPreviewRegistry) acquire(host string) (DataCarrierPreviewRoute, <-chan struct{}, bool) {
	if r == nil {
		return DataCarrierPreviewRoute{}, nil, false
	}
	normalized := normalizePreviewCarrierHost(host)
	r.mu.RLock()
	entry, ok := r.lookupHostLocked(normalized)
	if !ok {
		r.mu.RUnlock()
		return DataCarrierPreviewRoute{}, nil, false
	}
	value, done := entry.route, entry.done
	value.Hostname = normalized
	r.mu.RUnlock()
	return value, done, true
}

// HeldHosts lists the hostnames whose carrier is attached here and still live: what this node serves, which a node
// mesh announces to its peers (a visitor who reaches another node is forwarded here). A preview alias the server
// admitted on a route with a live carrier here is held exactly like the route's own name.
func (r *DataCarrierPreviewRegistry) HeldHosts() []string {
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
		if heldPreviewEntry(entry) {
			hosts = append(hosts, host)
		}
	}
	for _, alias := range aliases {
		host := normalizePreviewCarrierHost(alias)
		if r.byHost[host] != nil || nodemesh.ValidKey(host) != nil {
			continue // its own name (counted above) or one the wire cannot carry
		}
		if entry, ok := r.lookupHostLocked(host); ok && heldPreviewEntry(entry) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

func heldPreviewEntry(entry *dataCarrierPreviewRouteEntry) bool {
	route := entry.route
	if route.Server == nil || route.Kind != dataCarrierPreviewRouteKind && route.Kind != dataCarrierPreviewPrivateRouteKind && route.Kind != runtimewire.RouteKind {
		return false
	}
	select {
	case <-route.Server.Done():
		return false
	default:
		return true
	}
}

func (r *DataCarrierPreviewRegistry) Lookup(host string) (DataCarrierPreviewRoute, bool) {
	if r == nil {
		return DataCarrierPreviewRoute{}, false
	}
	normalized := normalizePreviewCarrierHost(host)
	r.mu.RLock()
	entry, ok := r.lookupHostLocked(normalized)
	if !ok {
		r.mu.RUnlock()
		return DataCarrierPreviewRoute{}, false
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
func (r *DataCarrierPreviewRegistry) RouteState(host string) (string, string, string, bool) {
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

func (r *DataCarrierPreviewRegistry) Route(routeID string) (DataCarrierPreviewRoute, bool) {
	if r == nil || connectorprotocol.ValidateIdentifier(routeID) != nil {
		return DataCarrierPreviewRoute{}, false
	}
	r.mu.RLock()
	entry, ok := r.byRoute[routeID]
	if !ok {
		r.mu.RUnlock()
		return DataCarrierPreviewRoute{}, false
	}
	route := entry.route
	r.mu.RUnlock()
	return route, true
}

func (r *DataCarrierPreviewRegistry) Len() int {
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
func (r *DataCarrierPreviewRegistry) Snapshot() []DataCarrierPreviewRoute {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	result := make([]DataCarrierPreviewRoute, 0, len(r.byRoute))
	for _, entry := range r.byRoute {
		result = append(result, entry.route)
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool {
		if result[i].OperationID != result[j].OperationID {
			return result[i].OperationID < result[j].OperationID
		}
		return result[i].RouteID < result[j].RouteID
	})
	return result
}

func (r *DataCarrierPreviewRegistry) Done() <-chan struct{} {
	if r == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return r.done
}

func (r *DataCarrierPreviewRegistry) Close() error {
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
		r.standby = make(map[string][]*dataCarrierPreviewRouteEntry)
		r.byRoute = make(map[string]*dataCarrierPreviewRouteEntry)
		r.byHost = make(map[string]*dataCarrierPreviewRouteEntry)
		r.mu.Unlock()
		close(r.done)
	})
	return nil
}

func sameDataCarrierPreviewRoute(left, right DataCarrierPreviewRoute) bool {
	return left.RouteID == right.RouteID && left.Hostname == right.Hostname && left.Kind == right.Kind && left.Revision == right.Revision && left.Identity == right.Identity && left.Server == right.Server && left.PreviewID == right.PreviewID && left.OperationID == right.OperationID && left.OwnerMachineID == right.OwnerMachineID && left.OwnerSessionID == right.OwnerSessionID && left.AccessMode == right.AccessMode && left.EdgeNodeID == right.EdgeNodeID && left.EdgeProcessEpoch == right.EdgeProcessEpoch && left.LeaseGeneration == right.LeaseGeneration && left.AttachmentGeneration == right.AttachmentGeneration && left.ConfigContentHash == right.ConfigContentHash && left.Endpoint == right.Endpoint && left.EndpointRoute == right.EndpointRoute && left.ExpiresAt.Equal(right.ExpiresAt) && left.MachineIdentityPublicKey == right.MachineIdentityPublicKey && left.MachineIdentityThumbprint == right.MachineIdentityThumbprint
}

// redialedDataCarrierPreviewRoute is the same registration (route, session, generations) arriving on another
// live connection of the same host session: a redial during an edge handover. It is not stale; the newer
// connection replaces the older one, which stays as a standby while its streams finish (retireLocked).
// Refusing it logged a route attach refusal for a route that kept serving (2026-11-12, gate .8).
func redialedDataCarrierPreviewRoute(old, next DataCarrierPreviewRoute) bool {
	if next.Server == nil || next.Server == old.Server {
		return false
	}
	select {
	case <-next.Server.Done():
		return false
	default:
	}
	next.Server, next.ExpiresAt = old.Server, old.ExpiresAt
	return sameDataCarrierPreviewRoute(old, next)
}

func newerDataCarrierPreviewRoute(old, next DataCarrierPreviewRoute) bool {
	if next.RouteID != old.RouteID || next.Hostname != old.Hostname || next.Kind != old.Kind ||
		next.Identity.AccountID != old.Identity.AccountID || next.Identity.HostID != old.Identity.HostID ||
		next.Identity.TunnelID != old.Identity.TunnelID || next.Identity.ConnectorID != old.Identity.ConnectorID || next.OperationID != old.OperationID || next.PreviewID != old.PreviewID || next.OwnerMachineID != old.OwnerMachineID || next.OwnerSessionID != old.OwnerSessionID || next.AccessMode != old.AccessMode || next.EdgeNodeID != old.EdgeNodeID {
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

// previewSignInDecision reports a signed-in viewer's decision for a public preview whose owner saved a list of
// viewers: the server issues it restricted ("private") on the public carrier route. A public decision never
// counts as one.
func previewSignInDecision(route DataCarrierPreviewRoute, decision connectorprotocol.IngressDecision) bool {
	return route.Kind == dataCarrierPreviewRouteKind && route.AccessMode == "public" && decision.Binding.Audience == "private"
}

func normalizePreviewCarrierHost(value string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	return strings.TrimSuffix(host, ".")
}

func validPreviewCarrierDomain(value string) bool {
	return validPreviewCarrierHost(value)
}

func validPreviewCarrierHost(value string) bool {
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

func previewHostInBaseDomain(host, base string) bool {
	suffix := "." + base
	prefix, ok := strings.CutSuffix(host, suffix)
	return ok && prefix != "" && !strings.Contains(prefix, ".")
}

// DataCarrierPreviewTransport speaks HTTP directly over an authenticated
// edge Server. It is a streaming RoundTripper: request and response bodies
// stay on the carrier stream and cancellation closes the stream immediately.
type DataCarrierPreviewTransport struct {
	registry         *DataCarrierPreviewRegistry
	openWait         time.Duration
	firstByteWait    time.Duration
	ingressRegistry  *DataCarrierRouteRegistry
	publicAuthority  func(context.Context, DataCarrierPreviewRoute) (connectorprotocol.IngressDecision, error)
	privateAuthority func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
}

type DataCarrierPreviewTransportConfig struct {
	Registry          *DataCarrierPreviewRegistry
	StreamOpenTimeout time.Duration
	// ResponseHeaderTimeout bounds the app's time to first byte; zero is originFirstByteTimeout.
	ResponseHeaderTimeout time.Duration
	IngressRegistry       *DataCarrierRouteRegistry
	PublicAuthority       func(context.Context, DataCarrierPreviewRoute) (connectorprotocol.IngressDecision, error)
	PrivateAuthority      func(context.Context, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error)
}

func NewDataCarrierPreviewTransport(config DataCarrierPreviewTransportConfig) (*DataCarrierPreviewTransport, error) {
	if config.Registry == nil {
		return nil, ErrDataCarrierPreviewRegistryInvalid
	}
	if config.StreamOpenTimeout == 0 {
		config.StreamOpenTimeout = dataCarrierPreviewDefaultOpenTimeout
	}
	if config.ResponseHeaderTimeout == 0 {
		config.ResponseHeaderTimeout = originFirstByteTimeout
	}
	if config.StreamOpenTimeout <= 0 || config.StreamOpenTimeout > time.Minute || config.ResponseHeaderTimeout < 0 {
		return nil, ErrDataCarrierPreviewRegistryInvalid
	}
	return &DataCarrierPreviewTransport{registry: config.Registry, openWait: config.StreamOpenTimeout, firstByteWait: config.ResponseHeaderTimeout, ingressRegistry: config.IngressRegistry, publicAuthority: config.PublicAuthority, privateAuthority: config.PrivateAuthority}, nil
}

func (t *DataCarrierPreviewTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.registry == nil || request == nil || request.URL == nil {
		return nil, ErrDataCarrierPreviewTransport
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	host := request.Host
	if host == "" {
		host = request.URL.Host
	}
	candidates := t.registry.candidates(host)
	if len(candidates) == 0 && t.registry.lost.recent(normalizePreviewCarrierHost(host)) {
		// The route's carrier just ended; hold for the machine's re-attach instead of an instant 503.
		awaitCarrier(request.Context(), carrierReattachWait, func() bool {
			candidates = t.registry.candidates(host)
			return len(candidates) > 0
		})
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: route is not ready", ErrDataCarrierPreviewRegistryUnavailable)
	}
	return t.roundTripCandidates(request, host, candidates)
}

// roundTripRoute sends request over one carrier of its route. sent reports whether request bytes
// may have reached the host; last lets it use a carrier whose host is draining.
func (t *DataCarrierPreviewTransport) roundTripRoute(request *http.Request, host string, route DataCarrierPreviewRoute, revoked <-chan struct{}, last bool) (_ *http.Response, sent bool, _ error) {
	decision, browser := request.Context().Value(browserDecisionKey{}).(connectorprotocol.IngressDecision)
	privateRequest, private := request.Context().Value(privateAccessRequestContextKey{}).(connectorprotocol.PrivateAccessRequest)
	if private && (route.AccessMode != "private" || privateRequest.Validate(time.Time{}) != nil || !privateAccessRouteMatches(privateRequest, previewRouteMatch(route))) {
		return nil, sent, ErrDataCarrierPreviewTransport
	}
	restricted := route.AccessMode == "private" || route.AccessMode == "team" || browser && previewSignInDecision(route, decision)
	if restricted && !private && (!browser || decision.Binding.Audience != route.AccessMode && !previewSignInDecision(route, decision) || decision.Binding.PublicationID != route.PreviewID || decision.Binding.Hostname != route.Hostname || decision.Binding.RouteGeneration < route.Revision) {
		return nil, sent, ErrDataCarrierPreviewTransport
	}
	if !restricted && (browser || private) || browser && private {
		return nil, sent, ErrDataCarrierPreviewTransport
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
		Kind:              previewStreamKind(request),
		SupportReference:  requestSupportReference(request),
	}
	if restricted && !private {
		open.Kind = "http_browser"
		if decision.Revalidate(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopPreviewStreamLifetime(lifetimeCancel)
			return nil, sent, ErrDataCarrierPreviewTransport
		}
		// The carrier registry independently checks the exact local admission.
		// Supply its bounded metadata only after validating current browser
		// authority; the target still verifies the full decision on the stream.
		openContext = datacarrier.WithPrivateAccessDecision(openContext, datacarrier.PrivateAccessDecision{
			Allowed: true, ExpiresAt: decision.ExpiresAt,
			ResourceID: route.PreviewID, RouteID: route.RouteID, OperationID: route.OperationID,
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
				stopPreviewStreamLifetime(lifetimeCancel)
				return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, err)
			}
		}
		if !ok || decision.NativeAuthorization == nil || decision.NativeAuthorization.Request != privateRequest || decision.Binding.PublicationID != route.PreviewID || decision.Revalidate(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopPreviewStreamLifetime(lifetimeCancel)
			return nil, sent, ErrDataCarrierPreviewTransport
		}
		openContext = datacarrier.WithPrivateAccessDecision(openContext, datacarrier.PrivateAccessDecision{Allowed: true, ExpiresAt: decision.ExpiresAt, ResourceID: privateRequest.ResourceID, RouteID: privateRequest.RouteID, OperationID: privateRequest.OperationID, CarrierSessionID: privateRequest.CarrierSessionID, RouteGeneration: privateRequest.RouteGeneration, ProcessGeneration: privateRequest.ProcessGeneration, ConfigGeneration: privateRequest.ConfigGeneration, Protocol: privateRequest.Protocol})
	}
	if !restricted && t.publicAuthority != nil {
		var err error
		decision, err = t.publicAuthority(openContext, route)
		if err != nil || decision.Binding.PublicationID != route.PreviewID || decision.Binding.Hostname != route.Hostname || decision.Binding.RouteGeneration < route.Revision || decision.Binding.Audience != "public" || decision.Authorize(decision, open, route.EdgeNodeID, route.EdgeProcessEpoch, time.Now().UTC()) != nil {
			cancelOpen()
			stopPreviewStreamLifetime(lifetimeCancel)
			return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, err)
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
			stopPreviewStreamLifetime(lifetimeCancel)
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
		stopPreviewStreamLifetime(lifetimeCancel)
		if t.routeReplaced(request, host, route) {
			return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, errPreviewRouteReplaced, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, sent, err
		}
		return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, err)
	}
	if restricted && !private {
		if err := connectorprotocol.WriteIngressDecision(stream, decision, time.Now().UTC()); err != nil {
			_ = stream.Close()
			stopPreviewStreamLifetime(lifetimeCancel)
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
	headerReader := &boundedPreviewResponseHeaderReader{reader: application, maximum: dataCarrierPreviewMaxResponseHeader}
	responseReader := bufio.NewReader(headerReader)
	response, err := readFinalHTTPResponse(responseReader, out)
	headerTimedOut := headerWait.finish()
	stopHeader()
	cancelHeader()
	if err != nil {
		stopCancel()
		stopPreviewStreamLifetime(lifetimeCancel)
		_ = application.Close()
		requestCloseErr := closeRequestBody()
		writeErr := <-writeDone
		if t.routeReplaced(request, host, route) {
			return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, errPreviewRouteReplaced, err, writeErr, requestCloseErr)
		}
		if headerTimedOut {
			return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, err, &dataCarrierPreviewResponseHeaderTimeoutError{timeout: t.firstByteWait}, writeErr, requestCloseErr)
		}
		return nil, sent, errors.Join(ErrDataCarrierPreviewTransport, err, request.Context().Err(), writeErr, requestCloseErr)
	}
	response.Request = request
	if response.StatusCode == http.StatusSwitchingProtocols {
		// ReverseProxy bridges upgraded connections only when the response body
		// is writable. Keep the buffered reader for bytes arriving with the 101.
		response.Body = &dataCarrierRouteUpgradeBody{reader: responseReader, stream: application, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: lifetimeCancel}
	} else {
		response.Body = &dataCarrierPreviewResponseBody{body: response.Body, stream: application, stopCancel: stopCancel, writeDone: writeDone, closeRequestBody: closeRequestBody, lifetimeCancel: lifetimeCancel}
	}
	return response, true, nil
}

func previewStreamKind(request *http.Request) string {
	if request != nil && strings.EqualFold(strings.TrimSpace(request.Header.Get("Upgrade")), "websocket") {
		return "websocket"
	}
	if request != nil && strings.HasPrefix(strings.ToLower(request.Header.Get("Content-Type")), "application/grpc") {
		return "grpc"
	}
	return "https"
}

type dataCarrierPreviewResponseBody struct {
	body             io.ReadCloser
	stream           io.Closer
	stopCancel       func() bool
	writeDone        <-chan error
	closeRequestBody func() error
	lifetimeCancel   context.CancelFunc
	once             sync.Once
	err              error
}

func (b *dataCarrierPreviewResponseBody) Read(payload []byte) (int, error) {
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

func (b *dataCarrierPreviewResponseBody) Close() error {
	if b == nil {
		return nil
	}
	b.once.Do(func() {
		stopPreviewStreamLifetime(b.lifetimeCancel)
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

func stopPreviewStreamLifetime(cancel context.CancelFunc) {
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
func (t *DataCarrierPreviewTransport) routeReplaced(request *http.Request, host string, route DataCarrierPreviewRoute) bool {
	current, _, ready := t.registry.acquire(host)
	return request.Context().Err() == nil && ready && current.RouteID == route.RouteID &&
		(current.Server != route.Server || current.Revision != route.Revision)
}
