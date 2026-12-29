package tunnelv1

import (
	"context"
	"crypto/sha256"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
)

// Schema is the public tunnel resource family identifier.
const Schema = "paperboat.tunnel/v1"

const (
	DesiredActive  = "active"
	DesiredPaused  = "paused"
	DesiredDeleted = "deleted"
	AccessPublic   = "public"
	AccessPrivate  = "private"
	AccessTeam     = "team"
)

// OriginRequest is the initial route target supplied when a durable tunnel is
// created. Credentials are intentionally not accepted in this v1 request.
type OriginRequest struct {
	Scheme       string  `json:"scheme"`
	Address      string  `json:"address"`
	PreserveHost *bool   `json:"preserve_host,omitempty"`
	HostOverride *string `json:"host_override,omitempty"`
	// AcknowledgeAbuseRisk confirms a target tunnelrouterules.AbusedService warns about.
	AcknowledgeAbuseRisk bool `json:"-"`
	// TLSPin is "sha256:<hex>" of the one certificate an https app may show; without it the certificate must verify.
	TLSPin string `json:"tls_pin,omitempty"`
}

// MutationInput carries the common idempotency and optimistic-concurrency
// inputs for a tunnel mutation. RequestHash is computed from the exact
// canonical request body by the HTTP boundary.
type MutationInput struct {
	ExpectedGeneration int64
	IdempotencyKey     string
	RequestHash        [sha256.Size]byte
}

type CreateTunnelRequest struct {
	Name       string
	AccessMode string
	Origin     OriginRequest
	// UDPOrigin makes a public TCP tunnel a UDP one as well: a second route at the same address and port number.
	UDPOrigin *OriginRequest
	// Service is the published service the tunnel opens; the origins then have no address of their own.
	Service *ServiceTarget
	// Subdomain is the label a web tunnel's address starts with; a random one when empty.
	Subdomain string
	ExpiresAt *time.Time
	// Region is the region of the workspace's own edges a TCP or UDP tunnel is in (id or exact name); empty for the primary one.
	Region string
	MutationInput
}

type PatchTunnelRequest struct {
	Name       *string
	AccessMode *string
	ExpiresAt  *time.Time
	// Subdomain, when set, moves the tunnel's public address to <Subdomain>.<base domain>.
	Subdomain *string
	// ExpirySet distinguishes an omitted expires_at field from an explicit
	// null, which removes an existing expiry.
	ExpirySet bool
	MutationInput
}

type TunnelView = tunnelv1.Tunnel

type MutationResult struct {
	Tunnel    TunnelView          `json:"tunnel"`
	Operation tunnelapi.Operation `json:"operation"`
	Replayed  bool                `json:"replayed"`
	Changed   bool                `json:"changed"`
}

type TunnelPage = tunnelv1.TunnelPage

type TunnelCounts = tunnelv1.TunnelCounts

type HealthDimension = tunnelv1.HealthDimension

type HealthDimensions = tunnelv1.HealthDimensions

type HealthView = tunnelv1.Health

type FloodProtection = tunnelv1.FloodProtection

type UntrustedCertificate = tunnelv1.UntrustedCertificate

// EndpointBuilder allocates a user-facing stable endpoint from the immutable
// endpoint identity. The name argument is retained at this boundary so callers
// do not need a coordinated interface change, but endpoint implementations must
// not derive public hostnames from it.
type EndpointBuilder func(name, stableEndpointID string) (string, error)

type Config struct {
	EndpointBuilder EndpointBuilder
	CursorKey       []byte
	Now             func() time.Time
	NewID           func(prefix string) (string, error)
	// NewEndpointID allocates the opaque UUID used as the leftmost managed
	// tunnel hostname label. It is separate from internal resource IDs so
	// changing the tunnel name can never change the public endpoint.
	NewEndpointID    func() (string, error)
	PublicTCPPortMin int32
	PublicTCPPortMax int32
	// ReservedSubdomains are the labels an owner may not choose as a tunnel address.
	ReservedSubdomains []string
	// AddressPolicy bounds an address change (move timeout, cooldown of the old name); required to change an address.
	AddressPolicy AddressPolicy
	// BandwidthThrottled, when set, reports whether the account's workspaces used their fair-use
	// bandwidth, so status can say traffic is slowed. It must fail open.
	BandwidthThrottled func(ctx context.Context, accountID string, at time.Time) bool
}

type ExpiryReconcileRequest struct {
	Now           time.Time
	Limit         int
	ActorID       string
	ActorType     string
	RequestID     string
	CorrelationID string
}
