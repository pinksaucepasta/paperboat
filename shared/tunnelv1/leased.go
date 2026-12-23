package tunnelv1

import (
	"encoding/json"
	"errors"
	"time"
)

// Schema and Kind name a tunnel document.
const (
	Schema = "paperboat.tunnel/v1"
	Kind   = "tunnel"
)

// DefaultRouteID is the route every tunnel is created with, and the only one of a temporary tunnel.
func DefaultRouteID(tunnelID string) string { return "rte_" + tunnelID + "_default" }

// Lease is what keeps a temporary tunnel: the pb command or daemon that renews it. A lasting tunnel has none.
type Lease struct {
	OwnerSessionID   string    `json:"owner_session_id"`
	OwnerSessionKind string    `json:"owner_session_kind"`
	Deadline         time.Time `json:"deadline"`
	LastRenewedAt    time.Time `json:"last_renewed_at"`
	// State is allocating, connecting, ready, origin_unavailable, owner_disconnected, expired or stopped; the three after it
	// are what it is made of.
	State           string `json:"state"`
	AllocationState string `json:"allocation_state"`
	EdgeState       string `json:"edge_state"`
	OriginState     string `json:"origin_state"`
	// EndpointState is ready, custom_domain_not_ready or ended: the last two have no address.
	EndpointState string `json:"endpoint_state"`
	// RouteID is its one route.
	RouteID string `json:"route_id"`
	// Permanent: the tunnel was made lasting; the lease only serves until every edge serves the tunnel itself.
	Permanent bool `json:"permanent,omitempty"`
}

// Leased is a temporary tunnel in one piece: the tunnel, the target of its one route and its lease. Its JSON is the
// Tunnel with a Lease.
type Leased struct {
	ID               string
	Name             string
	AccountID        string
	ActorID          string
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	Target           Target
	AccessMode       string
	Endpoint         string
	EndpointState    string
	LeaseDeadline    time.Time
	UserDeadline     *time.Time // the end its creator set
	State            string
	AllocationState  string
	EdgeState        string
	OriginState      string
	CreatedAt        time.Time
	LastRenewedAt    time.Time
	Domains          []Domain
	RouteID          string
	EffectiveAccess  string
	UpgradeURL       string
	AllowedViewers   *int
	AttachedTeamIDs  []string
	Permanent        bool
	Generation       int64
	ETag             string
	// CreateOperationID is the operation that made it. It is never part of the document.
	CreateOperationID string
}

func (l Leased) MarshalJSON() ([]byte, error) {
	target, desired := l.Target, "active"
	if l.EndpointState == "ended" {
		desired = "deleted"
	}
	domains := l.Domains
	if domains == nil {
		domains = []Domain{}
	}
	return json.Marshal(Tunnel{
		Schema: Schema, Kind: Kind, ID: l.ID, AccountID: l.AccountID, Name: l.Name, DesiredState: desired, AccessMode: l.AccessMode,
		Generation: l.Generation, ETag: l.ETag, StableEndpoint: l.Endpoint, CreatedByHostID: l.OwnerMachineID, CreatedByActorID: l.ActorID,
		ExpiresAt: l.UserDeadline, SummaryCode: l.State, CreatedAt: l.CreatedAt, UpdatedAt: l.CreatedAt, EffectiveAccess: l.EffectiveAccess,
		UpgradeURL: l.UpgradeURL, AllowedViewers: l.AllowedViewers, AttachedTeamIDs: l.AttachedTeamIDs, Target: &target, RouteCount: 1,
		Protocols: []string{"http"}, Domains: domains,
		Lease: &Lease{OwnerSessionID: l.OwnerSessionID, OwnerSessionKind: l.OwnerSessionKind, Deadline: l.LeaseDeadline, LastRenewedAt: l.LastRenewedAt,
			State: l.State, AllocationState: l.AllocationState, EdgeState: l.EdgeState, OriginState: l.OriginState, EndpointState: l.EndpointState,
			RouteID: l.RouteID, Permanent: l.Permanent},
	})
}

// ErrNotLeased is a document that is not a temporary tunnel.
var ErrNotLeased = errors.New("not a temporary tunnel")

func (l *Leased) UnmarshalJSON(raw []byte) error {
	var t Tunnel
	if err := json.Unmarshal(raw, &t); err != nil {
		return err
	}
	leased, err := t.Leased()
	if err == nil {
		*l = leased
	}
	return err
}

// Leased is the temporary tunnel t, or ErrNotLeased.
func (t Tunnel) Leased() (Leased, error) {
	if t.Schema != Schema || t.Kind != Kind || t.Lease == nil || t.Target == nil {
		return Leased{}, ErrNotLeased
	}
	return Leased{
		ID: t.ID, Name: t.Name, AccountID: t.AccountID, ActorID: t.CreatedByActorID, OwnerMachineID: t.CreatedByHostID,
		OwnerSessionID: t.Lease.OwnerSessionID, OwnerSessionKind: t.Lease.OwnerSessionKind, Target: *t.Target, AccessMode: t.AccessMode,
		Endpoint: t.StableEndpoint, EndpointState: t.Lease.EndpointState, LeaseDeadline: t.Lease.Deadline, UserDeadline: t.ExpiresAt,
		State: t.Lease.State, AllocationState: t.Lease.AllocationState, EdgeState: t.Lease.EdgeState, OriginState: t.Lease.OriginState,
		CreatedAt: t.CreatedAt, LastRenewedAt: t.Lease.LastRenewedAt, Domains: t.Domains, RouteID: t.Lease.RouteID,
		EffectiveAccess: t.EffectiveAccess, UpgradeURL: t.UpgradeURL, AllowedViewers: t.AllowedViewers, AttachedTeamIDs: t.AttachedTeamIDs,
		Permanent: t.Lease.Permanent, Generation: t.Generation, ETag: t.ETag,
	}, nil
}
