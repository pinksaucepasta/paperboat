package datacarrier

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrDurableAdmissionInvalid  = errors.New("invalid durable carrier admission")
	ErrDurableAdmissionMissing  = errors.New("durable carrier admission is not expected")
	ErrDurableAdmissionConflict = errors.New("durable carrier admission conflicts with current state")
	ErrDurableAdmissionExpired  = errors.New("durable carrier admission is expired")
)

// DurableAdmission is the public, server-issued binding used to admit a
// connector carrier. It is deliberately separate from ExpectedAdmission:
// temporary tunnels are ephemeral owner leases, while one durable connector identity
// may serve many tunnel routes. No bearer, private key, or credential secret
// is represented here.
type DurableAdmission struct {
	Identity                  Identity
	EdgeNodeID                string
	EdgeProcessEpoch          string
	AssignmentID              string
	RouteID                   string
	AssignmentGeneration      uint64
	RouteGeneration           uint64
	ConfigContentHash         string
	MachineIdentityPublicKey  string
	MachineIdentityThumbprint string
	State                     string
	ExpiresAt                 time.Time
	// ServesUntil ends new streams and carriers of a worker that another one of the same machine replaced; zero is no end.
	ServesUntil time.Time
}

// serving reports whether the assignment gets new streams.
func (a DurableAdmission) serving(now time.Time) bool {
	return (a.State == "staged" || a.State == "active") && (a.ServesUntil.IsZero() || now.Before(a.ServesUntil))
}

func (a DurableAdmission) Validate(nodeID, processEpoch string, now time.Time) error {
	if err := a.Identity.Validate(); err != nil {
		return carrierFailure{sentinel: ErrDurableAdmissionInvalid, cause: err}
	}
	if a.EdgeNodeID != nodeID || connectorprotocol.ValidateIdentifier(a.EdgeNodeID) != nil || a.EdgeProcessEpoch != processEpoch || connectorprotocol.ValidateOpaqueEpoch(a.EdgeProcessEpoch) != nil {
		return fmt.Errorf("%w: edge binding", ErrDurableAdmissionInvalid)
	}
	for _, value := range []string{a.AssignmentID, a.RouteID} {
		if connectorprotocol.ValidateIdentifier(value) != nil {
			return fmt.Errorf("%w: route binding", ErrDurableAdmissionInvalid)
		}
	}
	if a.AssignmentGeneration == 0 || a.RouteGeneration == 0 || a.ConfigContentHash == "" {
		return fmt.Errorf("%w: generations or config hash", ErrDurableAdmissionInvalid)
	}
	if a.State != "staged" && a.State != "active" && a.State != "draining" && a.State != "detached" {
		return fmt.Errorf("%w: state", ErrDurableAdmissionInvalid)
	}
	if !a.ExpiresAt.IsZero() && !a.ExpiresAt.After(now) {
		return ErrDurableAdmissionExpired
	}
	publicKey, err := base64url.Decode(a.MachineIdentityPublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: machine public key", ErrDurableAdmissionInvalid)
	}
	thumbprint, err := connectorprotocol.IdentityThumbprint(ed25519.PublicKey(publicKey))
	if err != nil || thumbprint != a.MachineIdentityThumbprint {
		return fmt.Errorf("%w: machine key thumbprint", ErrDurableAdmissionConflict)
	}
	if !validDurableContentHash(a.ConfigContentHash) {
		return fmt.Errorf("%w: config hash", ErrDurableAdmissionInvalid)
	}
	return nil
}

func validDurableContentHash(value string) bool {
	if len(value) != len("sha256:")+64 || value[:len("sha256:")] != "sha256:" {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if character < '0' || character > '9' && character < 'a' || character > 'f' {
			return false
		}
	}
	return true
}

type durableAdmissionEntry struct {
	identity                  Identity
	edgeProcessEpoch          string
	machineIdentityPublicKey  string
	machineIdentityThumbprint string
	byRoute                   map[string]DurableAdmission
}

// DurableAdmissionRegistry is the edge's authenticated durable carrier
// authority. It is keyed by the complete connector/session/config identity,
// while each identity entry contains many route assignments. Replacement is
// atomic, so a failed control pull preserves the last-known-good set.
type DurableAdmissionRegistry struct {
	nodeID       string
	processEpoch string

	mu     sync.RWMutex
	closed bool
	byID   map[string]durableAdmissionEntry
	// changed is closed (and replaced) by every Replace, so a carrier waiting to learn whether it
	// serves routes (an agent's runtime carrier, PLAN 3a) hears of new admissions at once.
	changed chan struct{}
}

// Changed returns a channel closed at the next Replace.
func (r *DurableAdmissionRegistry) Changed() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return r.changed
}

type DurableAdmissionRegistryConfig struct {
	NodeID       string
	ProcessEpoch string
}

func NewDurableAdmissionRegistry(config DurableAdmissionRegistryConfig) (*DurableAdmissionRegistry, error) {
	if connectorprotocol.ValidateIdentifier(config.NodeID) != nil || connectorprotocol.ValidateOpaqueEpoch(config.ProcessEpoch) != nil {
		return nil, ErrDurableAdmissionInvalid
	}
	return &DurableAdmissionRegistry{nodeID: config.NodeID, processEpoch: config.ProcessEpoch, byID: make(map[string]durableAdmissionEntry)}, nil
}

func (r *DurableAdmissionRegistry) NodeID() string {
	if r == nil {
		return ""
	}
	return r.nodeID
}

func (r *DurableAdmissionRegistry) ProcessEpoch() string {
	if r == nil {
		return ""
	}
	return r.processEpoch
}

// Replace installs one complete canonical assignment set. Draining and
// detached rows are retained for inspection but never authorize new streams.
// An admission it cannot take (invalid, older than the held one, or contradicting another) is left out and named in
// an AdmissionsLeftOut; what is held of that assignment stays.
func (r *DurableAdmissionRegistry) Replace(admissions []DurableAdmission, now time.Time) error {
	if r == nil {
		return ErrDurableAdmissionInvalid
	}
	next := make(map[string]durableAdmissionEntry)
	r.mu.RLock()
	currentGenerations := make(map[string]uint64)
	currentAdmissions := make(map[DurableAdmission]bool)
	for _, entry := range r.byID {
		for _, admission := range entry.byRoute {
			currentAdmissions[admission] = true
			key := assignmentFenceKey(admission)
			if admission.AssignmentGeneration > currentGenerations[key] {
				currentGenerations[key] = admission.AssignmentGeneration
			}
		}
	}
	r.mu.RUnlock()
	var cause error
	leftOut := make(map[string]string) // route by assignment
	leaveOut := func(admission DurableAdmission, err error) {
		cause = cmp.Or(cause, err)
		leftOut[assignmentFenceKey(admission)] = admission.RouteID
	}
	byIdentity := make(map[string][]DurableAdmission)
	for _, admission := range admissions {
		if err := admission.Validate(r.nodeID, r.processEpoch, now); err != nil {
			leaveOut(admission, err)
			continue
		}
		if held := currentGenerations[assignmentFenceKey(admission)]; admission.AssignmentGeneration < held && !currentAdmissions[admission] {
			// Opaque server ids and numbers only: the operator reads which assignment went backwards.
			leaveOut(admission, fmt.Errorf("%w: assignment %s of route %s is at generation %d, held %d", ErrDurableAdmissionConflict, admission.AssignmentID, admission.RouteID, admission.AssignmentGeneration, held))
			continue
		}
		key := durableIdentityKey(admission.Identity)
		byIdentity[key] = append(byIdentity[key], admission)
	}
	for key, group := range byIdentity {
		entry := newDurableAdmissionEntry(group[0])
		routes := make(map[string]int, len(group))
		contradictory := false
		for _, admission := range group {
			routes[admission.RouteID]++
			contradictory = contradictory || !entry.sameVerifier(admission)
		}
		for _, admission := range group {
			switch {
			case contradictory:
				leaveOut(admission, fmt.Errorf("%w: identity has conflicting verifier material", ErrDurableAdmissionConflict))
			case routes[admission.RouteID] > 1:
				leaveOut(admission, fmt.Errorf("%w: duplicate route assignment", ErrDurableAdmissionConflict))
			default:
				entry.byRoute[admission.RouteID] = admission
			}
		}
		if len(entry.byRoute) != 0 {
			next[key] = entry
		}
	}
	for admission := range currentAdmissions {
		if _, listed := leftOut[assignmentFenceKey(admission)]; !listed {
			continue
		}
		key := durableIdentityKey(admission.Identity)
		entry, exists := next[key]
		if !exists {
			entry = newDurableAdmissionEntry(admission)
			next[key] = entry
		}
		if _, taken := entry.byRoute[admission.RouteID]; !taken && entry.sameVerifier(admission) {
			entry.byRoute[admission.RouteID] = admission
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrCarrierClosed
	}
	r.byID = next
	if r.changed != nil {
		close(r.changed)
		r.changed = nil
	}
	if cause != nil {
		return &AdmissionsLeftOut{RouteIDs: slices.Collect(maps.Values(leftOut)), cause: cause}
	}
	return nil
}

// AdmissionsLeftOut is Replace's error when it could not take some of the admissions. All others are installed.
type AdmissionsLeftOut struct {
	RouteIDs []string
	cause    error // the first one's
}

func (e *AdmissionsLeftOut) Error() string { return e.cause.Error() }
func (e *AdmissionsLeftOut) Unwrap() error { return e.cause }

func newDurableAdmissionEntry(a DurableAdmission) durableAdmissionEntry {
	return durableAdmissionEntry{identity: a.Identity, edgeProcessEpoch: a.EdgeProcessEpoch, machineIdentityPublicKey: a.MachineIdentityPublicKey, machineIdentityThumbprint: a.MachineIdentityThumbprint, byRoute: make(map[string]DurableAdmission)}
}

func (e durableAdmissionEntry) sameVerifier(a DurableAdmission) bool {
	return e.machineIdentityPublicKey == a.MachineIdentityPublicKey && e.machineIdentityThumbprint == a.MachineIdentityThumbprint && e.edgeProcessEpoch == a.EdgeProcessEpoch
}

func (r *DurableAdmissionRegistry) Snapshot() []DurableAdmission {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	result := make([]DurableAdmission, 0)
	for _, entry := range r.byID {
		for _, admission := range entry.byRoute {
			result = append(result, admission)
		}
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool {
		if result[i].Identity != result[j].Identity {
			return durableIdentityKey(result[i].Identity) < durableIdentityKey(result[j].Identity)
		}
		return result[i].RouteID < result[j].RouteID
	})
	return result
}

// RouteCount is the number of distinct route ids with a staged or active
// assignment, however many carrier identities own them.
func (r *DurableAdmissionRegistry) RouteCount() int {
	if r == nil {
		return 0
	}
	routes := map[string]struct{}{}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, entry := range r.byID {
		for id, admission := range entry.byRoute {
			if admission.State == "staged" || admission.State == "active" {
				routes[id] = struct{}{}
			}
		}
	}
	return len(routes)
}

// HasIdentity reports whether the edge has a currently usable staged or
// active assignment for this exact connector carrier identity. A single
// identity may own many route IDs, so this is intentionally broader than a
// route lookup and is used only to select the owner of an authenticated
// server connection.
func (r *DurableAdmissionRegistry) HasIdentity(identity Identity, now time.Time) bool {
	if r == nil || identity.Validate() != nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return false
	}
	entry, ok := r.byID[durableIdentityKey(identity)]
	if !ok || entry.identity != identity {
		return false
	}
	for _, admission := range entry.byRoute {
		if admission.serving(now) {
			return true
		}
	}
	return false
}

// ForIdentity returns the currently usable route admissions for one exact
// carrier identity. The copy is stable and sorted for deterministic callers.
func (r *DurableAdmissionRegistry) ForIdentity(identity Identity, now time.Time) []DurableAdmission {
	if r == nil || identity.Validate() != nil {
		return nil
	}
	r.mu.RLock()
	entry, ok := r.byID[durableIdentityKey(identity)]
	result := make([]DurableAdmission, 0, len(entry.byRoute))
	if !r.closed && ok && entry.identity == identity {
		for _, admission := range entry.byRoute {
			if admission.serving(now) {
				result = append(result, admission)
			}
		}
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool { return result[i].RouteID < result[j].RouteID })
	return result
}

// MachineBinding returns the verifier material captured with the exact
// connector identity. The values are public-key metadata only and are used to
// keep an attached route registry from selecting an older same-identity
// carrier during credential/key replacement.
func (r *DurableAdmissionRegistry) MachineBinding(identity Identity, now time.Time) (string, string, bool) {
	if r == nil || identity.Validate() != nil {
		return "", "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return "", "", false
	}
	entry, ok := r.byID[durableIdentityKey(identity)]
	if !ok || entry.identity != identity {
		return "", "", false
	}
	for _, admission := range entry.byRoute {
		if admission.serving(now) {
			return entry.machineIdentityPublicKey, entry.machineIdentityThumbprint, true
		}
	}
	return "", "", false
}

// PeerBinding verifies both the enrolled machine public key and exactly one
// canonical carrier URI SAN. The SAN carries session/process/config/edge
// generations, which prevents same-key replacement ambiguity.
func (r *DurableAdmissionRegistry) PeerBinding(state tls.ConnectionState) (Identity, error) {
	if r == nil {
		return Identity{}, ErrDurableAdmissionMissing
	}
	if len(state.PeerCertificates) != 1 || state.PeerCertificates[0] == nil {
		return Identity{}, ErrDurableAdmissionMissing
	}
	certificate := state.PeerCertificates[0]
	publicKey, ok := certificate.PublicKey.(ed25519.PublicKey)
	if !ok || len(publicKey) != ed25519.PublicKeySize {
		return Identity{}, ErrDurableAdmissionMissing
	}
	encoded := base64.RawURLEncoding.EncodeToString(publicKey)
	thumbprint, err := connectorprotocol.IdentityThumbprint(publicKey)
	if err != nil {
		return Identity{}, ErrDurableAdmissionMissing
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return Identity{}, ErrCarrierClosed
	}
	var matched Identity
	found, keyKnown, live := false, false, false
	now := time.Now().UTC()
	for _, entry := range r.byID {
		if entry.machineIdentityPublicKey != encoded || entry.machineIdentityThumbprint != thumbprint {
			continue
		}
		keyKnown = true
		for _, admission := range entry.byRoute {
			if !admission.serving(now) || !admission.ExpiresAt.IsZero() && !admission.ExpiresAt.After(now) {
				continue
			}
			live = true
			binding := connectorprotocol.CarrierIdentityBinding{AccountID: admission.Identity.AccountID, HostID: admission.Identity.HostID, TunnelID: admission.Identity.TunnelID, ConnectorID: admission.Identity.ConnectorID, SessionID: admission.Identity.SessionID, ProcessGeneration: admission.Identity.ProcessGeneration, ConfigGeneration: admission.Identity.Generation, EdgeProcessEpoch: admission.EdgeProcessEpoch}
			if connectorprotocol.MatchCarrierIdentityURN(certificate.URIs, binding) != nil {
				continue
			}
			if found && matched != admission.Identity {
				return Identity{}, ErrDurableAdmissionConflict
			}
			matched = admission.Identity
			found = true
		}
	}
	if !found {
		return Identity{}, fmt.Errorf("%w: %w", ErrDurableAdmissionMissing, refusal(len(r.byID) != 0, keyKnown, live))
	}
	return matched, nil
}

func (r *DurableAdmissionRegistry) AuthorizeStream(ctx context.Context, identity Identity, open StreamOpen) error {
	if ctx == nil {
		return ErrDurableAdmissionInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := identity.Validate(); err != nil || !identity.matches(open) {
		return ErrIdentityMismatch
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return ErrCarrierClosed
	}
	entry, ok := r.byID[durableIdentityKey(identity)]
	if !ok {
		return ErrDurableAdmissionMissing
	}
	admission, ok := entry.byRoute[open.RouteID]
	if !ok {
		return ErrDurableAdmissionMissing
	}
	if !admission.serving(time.Now()) {
		return ErrDurableAdmissionMissing
	}
	return nil
}

func (r *DurableAdmissionRegistry) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.closed = true
	r.byID = make(map[string]durableAdmissionEntry)
	r.mu.Unlock()
	return nil
}

func durableIdentityKey(identity Identity) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d", identity.AccountID, identity.HostID, identity.TunnelID, identity.ConnectorID, identity.SessionID, identity.ProcessGeneration, identity.Generation)
}

// AnyPeerBinding and AnyAuthorizer compose tunnel and durable authorities
// without making either registry understand the other's resource model.
func AnyPeerBinding(bindings ...PeerBinding) PeerBinding {
	return func(state tls.ConnectionState) (Identity, error) {
		var failures []error
		for _, binding := range bindings {
			if binding == nil {
				continue
			}
			identity, err := binding(state)
			if err == nil {
				return identity, nil
			}
			failures = append(failures, err)
		}
		if len(failures) == 0 {
			return Identity{}, ErrDurableAdmissionMissing
		}
		// The most specific refusal goes first, so errors.As names it in the handshake log.
		var best CarrierRefusal
		for _, failure := range failures {
			var reason CarrierRefusal
			if errors.As(failure, &reason) && reason > best {
				best = reason
			}
		}
		if best != 0 {
			failures = append([]error{best}, failures...)
		}
		return Identity{}, carrierFailure{sentinel: ErrDurableAdmissionMissing, cause: errors.Join(failures...)}
	}
}

func AnyAuthorizer(authorizers ...Authorizer) Authorizer {
	return AuthorizerFunc(func(ctx context.Context, identity Identity, open StreamOpen) error {
		var failures []error
		for _, authorizer := range authorizers {
			if authorizer == nil {
				continue
			}
			if err := authorizer.AuthorizeStream(ctx, identity, open); err == nil {
				return nil
			} else {
				failures = append(failures, err)
			}
		}
		if len(failures) == 0 {
			return ErrDurableAdmissionMissing
		}
		return carrierFailure{sentinel: ErrDurableAdmissionMissing, cause: errors.Join(failures...)}
	})
}

var _ Authorizer = (*DurableAdmissionRegistry)(nil)

// assignmentFenceKey scopes the assignment-generation fence to one assignment of a route: a replay
// of an older generation of that assignment is refused, while a different assignment of the same
// route (a tunnel moving from its connector onto the agent's runtime carrier, whose engine
// assignment counts its own generations) is not compared with it (prod 2026-10-26: every
// reconcile failed on an edge that held the connector assignment as last-known-good).
func assignmentFenceKey(a DurableAdmission) string {
	return a.Identity.AccountID + "\x00" + a.Identity.HostID + "\x00" + a.RouteID + "\x00" + a.AssignmentID
}
