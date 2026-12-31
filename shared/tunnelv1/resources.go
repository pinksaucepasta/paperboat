// Package tunnelv1 is the durable-tunnel resource wire the control plane serves and the CLI reads: tunnels, routes,
// domains, health, logs, events and operations. The server's output defines every document; the CLI decodes them
// tolerantly (shared/wirejson) and validates what it uses. Request inputs stay per side: the server's are flattened and
// carry the idempotency mutation, the CLI's nested and optional.
package tunnelv1

import (
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

// Tunnel is the safe durable tunnel representation. It contains no
// reusable credential material.
type Tunnel struct {
	Schema           string     `json:"schema"`
	Kind             string     `json:"kind"`
	ID               string     `json:"id"`
	AccountID        string     `json:"account_id"`
	Name             string     `json:"name"`
	DesiredState     string     `json:"desired_state"`
	AccessMode       string     `json:"access_mode"`
	Generation       int64      `json:"generation"`
	ETag             string     `json:"etag"`
	StableEndpointID string     `json:"stable_endpoint_id"`
	StableEndpoint   string     `json:"stable_endpoint"`
	CreatedByHostID  string     `json:"created_by_host_id"`
	CreatedByActorID string     `json:"created_by_actor_id"`
	ExpiresAt        *time.Time `json:"expires_at"`
	SummaryCode      string     `json:"summary_code"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	// AddressChange is present while the tunnel is moving to a new address, and after a move that was undone, until
	// the next change to the tunnel's operations.
	AddressChange *AddressChange `json:"address_change,omitempty"`
	// EffectiveAccess is who can open it: public, signin_required_free (a public tunnel on the Free
	// plan: its owner and the people they add, signed in, or an access key), private or team. UpgradeURL is the console
	// Billing page that lifts the Free gate or starts a tunnel PausedByPlan again, set only with one of them.
	EffectiveAccess string `json:"effective_access,omitempty"`
	UpgradeURL      string `json:"upgrade_url,omitempty"`
	// PausedByPlan: it is paused because its workspace has more tunnels than the Free plan runs. It starts again by itself on
	// Pro, or now when another one makes room for it.
	PausedByPlan bool `json:"paused_by_plan,omitempty"`
	// AllowedViewers is how many people and email domains its lists let in besides its owner; absent while no list
	// limits it.
	AllowedViewers *int `json:"allowed_viewers,omitempty"`
	// OpenToAccessRules is a private tunnel of a team, or on a team's machine, without a list: its owner opens it, and
	// whoever an access rule of the team allows. Without it a private tunnel nobody is listed on is its owner's alone.
	OpenToAccessRules bool `json:"open_to_access_rules,omitempty"`
	// OwnerTeamID is the team it belongs to; absent for a personal one.
	OwnerTeamID string `json:"owner_team_id,omitempty"`
	// AccessChoices is what the reader may change who can open it to: an access mode, or people for its list of people and
	// its access keys (server tunnelstore.AccessChoices); team only for a team's tunnel. On a read of one tunnel only, and
	// absent when they may change nothing.
	AccessChoices []string `json:"access_choices,omitempty"`
	// AttachedTeamIDs are the teams its owner attached it to. Read responses only, and only to the owner.
	AttachedTeamIDs []string `json:"attached_team_ids,omitempty"`
	// Region is where visitors of its public TCP and UDP ports come in; absent for a tunnel without any.
	Region *Region `json:"region,omitempty"`
	// Target is where the tunnel's first route leads on its machine; RouteCount is how many routes it has. Read and list
	// responses only, absent for a tunnel without routes.
	Target     *Target `json:"target,omitempty"`
	RouteCount int     `json:"route_count,omitempty"`
	// Protocols are what all its routes serve, sorted: http, tcp, tls and udp. With Target.
	Protocols []string `json:"protocols,omitempty"`
	// Lease is set while the tunnel is temporary: it ends with its lease. Domains then lists its custom domains.
	Lease   *Lease   `json:"lease,omitempty"`
	Domains []Domain `json:"domains,omitempty"`
}

// RunsOnFree says that a tunnel its plan paused can run on the Free plan in another's place, by the Protocols of all its
// routes: Free has room for web tunnels, not for public TCP and UDP ports.
func RunsOnFree(protocols []string) bool {
	return !slices.Contains(protocols, "tcp") && !slices.Contains(protocols, "udp")
}

// Region is a region of Paperboat's edges or of the workspace's own. Online: an edge of it serves now.
type Region struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// Target is a service on a machine: "http" and "127.0.0.1:3000", or "home:80" for a published one.
type Target struct {
	Scheme  string `json:"scheme"`
	Address string `json:"address"`
	// HostHeader is the Host the service receives instead of the public one (a temporary tunnel's http, https and h2c targets).
	HostHeader string `json:"host_header,omitempty"`
}

// EffectiveAccessSignInFree is a public temporary tunnel or HTTP tunnel on the Free plan: browser page loads sign in first.
const EffectiveAccessSignInFree = "signin_required_free"

// AddressChange is the state of a tunnel's last address change: State "moving" (the new address is published
// next to the current one and the edges have not all confirmed it yet) or "failed" (the move was undone; the
// current address is unchanged). Hostname is the address it moves (or tried to move) to; ReasonCode, on a failed
// move, says why: tunnel_address_not_ready, subdomain_taken, address_blocked, tunnel_paused or tunnel_deleted.
type AddressChange struct {
	State      string    `json:"state"`
	Hostname   string    `json:"hostname"`
	ReasonCode string    `json:"reason_code,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type TunnelPage struct {
	Items      []Tunnel `json:"items"`
	NextCursor string   `json:"next_cursor,omitempty"`
	Total      int      `json:"total"` // every tunnel the cursor pages through with these filters
	// Counts is set on GET /v1/tunnels.
	Counts *TunnelCounts `json:"counts,omitempty"`
}

// TunnelCounts is how many tunnels run, and how many are paused.
type TunnelCounts struct {
	Live   int `json:"live"`
	Paused int `json:"paused"`
}

type HealthDimension struct {
	Status string `json:"status"`
	Code   string `json:"code"`
}

type HealthDimensions struct {
	Service     HealthDimension `json:"service"`
	Edge        HealthDimension `json:"edge"`
	Config      HealthDimension `json:"config"`
	Route       HealthDimension `json:"route"`
	Origin      HealthDimension `json:"origin"`
	DNS         HealthDimension `json:"dns"`
	Certificate HealthDimension `json:"certificate"`
	Access      HealthDimension `json:"access"`
	Update      HealthDimension `json:"update"`
}

type Health struct {
	Schema        string           `json:"schema"`
	Kind          string           `json:"kind"`
	ResourceKind  string           `json:"resource_kind"`
	ResourceID    string           `json:"resource_id"`
	OverallCode   string           `json:"overall_code"`
	Dimensions    HealthDimensions `json:"dimensions"`
	Summary       string           `json:"summary"`
	Since         time.Time        `json:"since"`
	Retrying      bool             `json:"retrying"`
	NextRetryAt   *time.Time       `json:"next_retry_at,omitempty"`
	RepairAction  string           `json:"repair_action"`
	CorrelationID string           `json:"correlation_id"`
	// FloodProtection is set when Paperboat's own edge limits refused some of this tunnel's traffic
	// recently, so the owner learns why visitors saw "busy" (edge abuse plan 6.4).
	FloodProtection *FloodProtection `json:"flood_protection,omitempty"`
	// UntrustedCertificate is set while an app is closed to visitors because nobody vouches for its certificate.
	UntrustedCertificate *UntrustedCertificate `json:"untrusted_certificate,omitempty"`
}

// UntrustedCertificate is what the owner can pin on the route to trust exactly this certificate.
type UntrustedCertificate struct {
	RouteID string `json:"route_id"`
	Pin     string `json:"pin"`
}

// FloodProtection counts what the edges refused for flood protection: client addresses over their
// per-address limit, or the link over its share of an edge.
type FloodProtection struct {
	Refused int64     `json:"refused"`
	Since   time.Time `json:"since"`
	Summary string    `json:"summary"`
}

type RouteHostMatch struct {
	Type           string `json:"type"`
	Hostname       string `json:"hostname,omitempty"`
	WildcardLabels *int   `json:"wildcard_labels,omitempty"`
}

type RouteTLS struct {
	Verification              string  `json:"verification"`
	ServerName                *string `json:"server_name,omitempty"`
	CA                        *string `json:"ca_pem,omitempty"`
	ClientCredentialReference *string `json:"client_credential_reference,omitempty"`
	Pin                       *string `json:"pin,omitempty"`
}

// RouteService is the published service a route leads to: an app, or a port of a device. Name is in responses only.
type RouteService struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Port int    `json:"port"`
}

// RouteOrigin with a Service has the service's name and port as its Address ("home:80"): the server knows where that is now and
// does not read what a request says there.
type RouteOrigin struct {
	Scheme       string        `json:"scheme"`
	Address      string        `json:"address"`
	Service      *RouteService `json:"service,omitempty"`
	PreserveHost bool          `json:"preserve_host"`
	HostOverride *string       `json:"host_override,omitempty"`
	TLS          *RouteTLS     `json:"tls,omitempty"`
	// AcknowledgeAbuseRisk is sent only: the owner confirmed sharing a UDP service that is often abused (tunnelrouterules.AbusedService).
	AcknowledgeAbuseRisk bool `json:"acknowledge_abuse_risk,omitempty"`
}

type Route struct {
	Schema               string         `json:"schema"`
	Kind                 string         `json:"kind"`
	ID                   string         `json:"id"`
	TunnelID             string         `json:"tunnel_id"`
	Name                 string         `json:"name"`
	Protocol             string         `json:"protocol"`
	HostMatch            RouteHostMatch `json:"host_match"`
	PathPrefix           *string        `json:"path_prefix,omitempty"`
	Origin               RouteOrigin    `json:"origin"`
	Priority             int32          `json:"priority"`
	ConnectTimeoutMS     int32          `json:"connect_timeout_ms"`
	IdleTimeoutMS        int32          `json:"idle_timeout_ms"`
	MaxConcurrentStreams int32          `json:"max_concurrent_streams"`
	DesiredState         string         `json:"desired_state"`
	Generation           int64          `json:"generation"`
	ETag                 string         `json:"etag"`
	PublicTCPListenerID  string         `json:"public_tcp_listener_id,omitempty"`
	PublicTCPPort        int32          `json:"public_tcp_port,omitempty"`
	PublicUDPPort        int32          `json:"public_udp_port,omitempty"`
	// ProxyProtocol says which packets of a udp route carry the client's address (PROXY v2) to the service: off, first or every.
	ProxyProtocol string `json:"proxy_protocol,omitempty"`
	// RewriteRules are the route's header, path and redirect rules, omitted when there are none.
	RewriteRules *tunnelrouterules.Rules `json:"rewrite_rules,omitempty"`
}

type RoutePage struct {
	Items      []Route `json:"items"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

type DomainDNS struct {
	Target          string     `json:"target"`
	ObservedRecords []string   `json:"observed_records"`
	LastCheckedAt   *time.Time `json:"last_checked_at,omitempty"`
}

type DomainCertificate struct {
	State     string         `json:"state"`
	Reference string         `json:"reference,omitempty"`
	ExpiresAt *time.Time     `json:"expires_at,omitempty"`
	Failure   map[string]any `json:"failure,omitempty"`
}

type Domain struct {
	Schema              string            `json:"schema"`
	Kind                string            `json:"kind"`
	ID                  string            `json:"id"`
	AccountID           string            `json:"account_id"`
	TunnelID            string            `json:"tunnel_id"`
	RouteID             string            `json:"route_id"`
	Hostname            string            `json:"hostname"`
	MatchType           string            `json:"match_type"`
	WildcardLabels      *int              `json:"wildcard_labels,omitempty"`
	CertificateStrategy string            `json:"certificate_strategy"`
	State               string            `json:"state"`
	DNS                 DomainDNS         `json:"dns"`
	Certificate         DomainCertificate `json:"certificate"`
	Generation          int64             `json:"generation"`
	ETag                string            `json:"etag"`
}

type DomainPage struct {
	Items      []Domain `json:"items"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

type LogEntry struct {
	Schema        string         `json:"schema"`
	Kind          string         `json:"kind"`
	ID            string         `json:"id"`
	TunnelID      string         `json:"tunnel_id,omitempty"`
	RouteID       string         `json:"route_id,omitempty"`
	ConnectorID   string         `json:"connector_id,omitempty"`
	SessionID     string         `json:"session_id,omitempty"`
	Level         string         `json:"level"`
	Component     string         `json:"component"`
	Code          string         `json:"code"`
	Message       string         `json:"message"`
	Metadata      map[string]any `json:"metadata"`
	CorrelationID string         `json:"correlation_id"`
	OccurredAt    time.Time      `json:"occurred_at"`
	Cursor        string         `json:"cursor"`
}

type LogPage struct {
	Items      []LogEntry `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type Operation struct {
	Schema        string     `json:"schema"`
	Kind          string     `json:"kind"`
	ID            string     `json:"id"`
	ResourceKind  string     `json:"resource_kind"`
	ResourceID    string     `json:"resource_id"`
	Phase         string     `json:"phase"`
	State         string     `json:"state"`
	Progress      int        `json:"progress"`
	Retrying      bool       `json:"retrying"`
	NextRetryAt   *time.Time `json:"next_retry_at,omitempty"`
	Error         *APIError  `json:"error,omitempty"`
	CorrelationID string     `json:"correlation_id"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type EventActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type Event struct {
	Schema        string         `json:"schema"`
	Kind          string         `json:"kind"`
	ID            string         `json:"id"`
	Cursor        string         `json:"cursor"`
	EventType     string         `json:"event_type"`
	ResourceKind  string         `json:"resource_kind"`
	ResourceID    string         `json:"resource_id"`
	OccurredAt    time.Time      `json:"occurred_at"`
	Actor         EventActor     `json:"actor"`
	CorrelationID string         `json:"correlation_id"`
	SafeMetadata  map[string]any `json:"safe_metadata"`
}

type EventPage struct {
	Items      []Event `json:"items"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

// APIError is the shared error contract. Message is safe for users and all
// branching fields are typed so callers never inspect the message text.
type APIError struct {
	Schema        string         `json:"schema"`
	Kind          string         `json:"kind"`
	Code          string         `json:"code"`
	Component     string         `json:"component"`
	Message       string         `json:"message"`
	Outcome       string         `json:"outcome"`
	Retryable     bool           `json:"retryable"`
	RetryAt       *time.Time     `json:"retry_at,omitempty"`
	RepairAction  string         `json:"repair_action,omitempty"`
	RequestID     string         `json:"request_id"`
	CorrelationID string         `json:"correlation_id"`
	Details       map[string]any `json:"details,omitempty"`
}
