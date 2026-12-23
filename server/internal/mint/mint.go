// Package mint signs and verifies the control plane's credentials and proofs with Ed25519 keys chosen
// by key id: runtime credentials, health, revocation and machine-events proofs, visitor assertions for
// gated routes, network configurations, relay grants and regional relay candidates. Each credential
// class has its own token type and lifetime bound so one class cannot be mistaken for another, and
// signing keys rotate in phases.
package mint

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

const (
	ProofType   = "t3-cloud-mint+jwt"
	ProofScope  = "environment:connect"
	RevokeType  = "t3-cloud-revoke+jwt"
	RevokeScope = "environment:revoke"
	HealthType  = "t3-cloud-health+jwt"
	HealthScope = "environment:health"
	MaxProofTTL = 5 * time.Minute
	// MachineEventsType is the typ of a signed machine-event answer (see SignMachineEvents).
	MachineEventsType = "paperboat-machine-events+jwt"
	// MachineEventsAnswerLifetime bounds one answer; a client checks it on the answer it just received.
	MachineEventsAnswerLifetime = time.Minute
	// VisitorAssertionType is the typ of the signed visitor identity an app behind a gated (team or
	// private) route receives in Paperboat-Visitor-Assertion (see SignVisitorAssertion).
	VisitorAssertionType = "paperboat-visitor+jwt"
)

// SignVisitorAssertion signs who is visiting a gated route, for the app behind it to verify against
// the published JWKS (as Cloudflare Access's Cf-Access-Jwt-Assertion). aud is the route's public
// hostname, so an assertion for one app is useless at another, and no Paperboat verifier accepts it.
func (p *Provider) SignVisitorAssertion(issuer, hostname, subject, email, name, teamID string, issuedAt, expiresAt time.Time) (string, error) {
	if p == nil || strings.TrimSpace(issuer) == "" || hostname == "" || subject == "" || !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > MaxProofTTL {
		return "", errors.New("visitor assertion claims are invalid")
	}
	claims := map[string]any{"iss": issuer, "aud": hostname, "sub": subject, "email": email, "iat": issuedAt.Unix(), "nbf": issuedAt.Unix(), "exp": expiresAt.Unix()}
	if name != "" {
		claims["name"] = name
	}
	if teamID != "" {
		claims["team_id"] = teamID
	}
	return p.signClaims(VisitorAssertionType, claims)
}

// SignNetworkConfiguration signs a network configuration that passes every client's own Check. Keeping this entry
// point separate prevents network configuration from being minted through the generic operation-credential policy
// table.
func (p *Provider) SignNetworkConfiguration(c peernetwork.Configuration) (string, error) {
	if p == nil {
		return "", errors.New("network configuration signer is not configured")
	}
	if err := c.Check(time.Unix(c.IssuedAt, 0)); err != nil {
		return "", fmt.Errorf("network configuration claims are invalid: %w", err)
	}
	// Its exp is a refresh hint: the configuration stays in force until replaced or revoked, and lives no longer than
	// the relay grants it travels with.
	if c.ExpiresAt-c.IssuedAt > int64(relaylimits.MaxGrantLifetime/time.Second) {
		return "", errors.New("network configuration lifetime is too long")
	}
	return p.signClaims(peernetwork.ConfigurationType, c)
}

// SignRelayGrant signs an endpoint- and relay-process-bound routing grant.
// Relay admission has its own token type so it cannot be confused with endpoint
// network configuration or the regional discovery projection. The claims are the
// shared peernetwork.RelayGrant the relay decodes strictly.
func (p *Provider) SignRelayGrant(g peernetwork.RelayGrant) (string, error) {
	if p == nil {
		return "", errors.New("relay grant signer is not configured")
	}
	// Relays and CLIs apply this same Check; the grant's own iat is its issuing clock (the caller's, which tests move).
	if err := g.Check(time.Unix(g.IssuedAt, 0)); err != nil {
		return "", fmt.Errorf("relay grant claims are invalid: %w", err)
	}
	return p.signClaims(peernetwork.RelayGrantType, g)
}

// SignManagedSSHCASet signs a machine's managed SSH CA set that passes the hosts' own Check, under its own typ so it
// cannot be confused with any other token.
func (p *Provider) SignManagedSSHCASet(c managedssh.CASetClaims) (string, error) {
	if p == nil {
		return "", errors.New("managed SSH CA set signer is not configured")
	}
	if err := c.Check(time.Unix(c.IssuedAt, 0)); err != nil {
		return "", fmt.Errorf("managed SSH CA set claims are invalid: %w", err)
	}
	return p.signClaims(managedssh.CASetType, c)
}

// SignPairingOwner signs which account a pairing token enrols into, under its own typ.
func (p *Provider) SignPairingOwner(c managedssh.PairingOwnerClaims) (string, error) {
	if p == nil {
		return "", errors.New("pairing owner signer is not configured")
	}
	if err := c.Check(time.Unix(c.IssuedAt, 0)); err != nil {
		return "", fmt.Errorf("pairing owner claims are invalid: %w", err)
	}
	return p.signClaims(managedssh.PairingOwnerType, c)
}

func validBrowserKeyDigest(value string) bool {
	decoded, err := base64url.Decode(value)
	return err == nil && len(decoded) == sha256.Size && base64.RawURLEncoding.EncodeToString(decoded) == value
}

// SignRegionalCandidates signs the endpoint-bound registry projection, which lives as long as the relay grants it
// names (relaylimits.MaxGrantLifetime), and only one clients' own Check accepts. It deliberately cannot be minted
// through operation credentials.
func (p *Provider) SignRegionalCandidates(c peernetwork.RegionalCandidates) (string, error) {
	if p == nil {
		return "", errors.New("regional candidate signer is not configured")
	}
	if err := c.Check(time.Unix(c.IssuedAt, 0)); err != nil {
		return "", fmt.Errorf("regional candidate claims are invalid: %w", err)
	}
	return p.signClaims(peernetwork.RegionalCandidatesType, c)
}

type Key struct {
	ID         string
	PrivateKey ed25519.PrivateKey
}

// Provider signs and verifies infrastructure proofs with Ed25519 keys selected by kid.
// Prior art: teleport lib/auth/rotate.go (a signing key leaves service through a phased
// state change, never an in-place edit of the set verifiers read); this type keeps one
// set of keys plus a withdrawn set that is published in the same trust document.
type Provider struct {
	admissionLifetime time.Duration
	mu                sync.RWMutex
	activeID          string
	keys              map[string]ed25519.PrivateKey
	withdrawn         map[string]struct{}
	maxAge            time.Duration
}

type ProofInput struct {
	Issuer             string
	EnvironmentID      string
	UserID             string
	CLIClientSessionID string
	JTI                string
	Nonce              string
	IssuedAt           time.Time
	ExpiresAt          time.Time
}

type RevocationInput struct {
	ProofInput
	SessionIDs []string
	Reason     string
}

type ConfigCompareBinding struct {
	AssignmentID           string `json:"assignment_id"`
	AssignmentVersion      int64  `json:"assignment_version"`
	ConfigPath             string `json:"path"`
	ConflictRevision       string `json:"conflict_revision"`
	ExpectedRemoteRevision string `json:"expected_remote_revision"`
}

type CredentialInput struct {
	Issuer          string
	Audience        string
	Subject         string
	JTI             string
	IssuedAt        time.Time
	ExpiresAt       time.Time
	CredentialClass string
	Scopes          []string
	EnvironmentID   string
	// AccountID is the account/tenant binding for credentials that cross the
	// control-plane to a user-owned machine. It is intentionally separate from
	// EnvironmentID: an environment is an execution target, not an authority
	// boundary.
	AccountID              string
	WorkspaceID            string
	ActorAccountID         string
	EnrollmentID           string
	AssignmentID           string
	AssignmentVersion      int64
	ConfigPath             string
	ConflictRevision       string
	ExpectedRemoteRevision string
	WarningRevision        string
	HelperID               string
	MachineID              string
	SourceMachineID        string
	TransferDirection      string
	DeliveryClientID       string // file_transfer to an app: the only client that may collect the spooled files
	UserID                 string
	ActorID                string
	CLIClientSessionID     string
	BrowserAttachmentID    string
	BrowserPublicKeySHA256 string
	SessionID              string
	OperationID            string
	PreviewID              string
	OwnerSessionID         string
	OwnerSessionKind       string `json:"owner_session_kind,omitempty"`
	IdempotencyKey         string
	RequestID              string
	CorrelationID          string
	TargetScheme           string
	TargetAddress          string
	AccessMode             string
	Endpoint               string
	LeaseDeadline          time.Time
	UserDeadline           *time.Time
	LeaseETag              string
	State                  string
	AllocationState        string
	EdgeState              string
	OriginState            string
	CreatedAt              time.Time
	LastRenewedAt          time.Time
	ExpectedGeneration     int64
	RequestHash            string
	KeyThumbprint          string
	ConnectorID            string
	ResourceKind           string
	ResourceID             string
	RouteID                string
	Protocol               string
	CarrierSessionID       string
	ProcessGeneration      int64
	ConfigGeneration       int64
	SessionGeneration      int64
	AssignmentGeneration   int64
	Method                 string
	Host                   string
	Path                   string
	InstallationGeneration int64
	EdgeNodeID             string
	EdgeProcessEpoch       string
	IntentID               string
	EndpointID             string
	PeerEndpointID         string
	AttemptGeneration      int64
	NetworkGeneration      int64
	PeerRole               string
	RouteAllocation        string
	RouteGeneration        int64
	TargetGeneration       int64
	BootID                 string
	PolicyGeneration       int64
	AnnouncementGeneration int64
	InitiatorEndpointID    string
	ResponderEndpointID    string
	// TransferMode and MaxBytes bind a file_transfer credential: automatic carries the declared
	// total as MaxBytes (the destination cuts a stream past it); unlimited has no bound and is
	// refused by the destination over a Paperboat-hosted relay path.
	TransferMode string
	MaxBytes     int64
	// ApprovedFiles and ApprovedBytes are the number of files and total size a teammate's request was approved with.
	ApprovedFiles  int
	ApprovedBytes  int64
	RelayByteLimit int64
	RelayCarriers  []string
	// Email and Name are the person a native_private credential connects; TokenName is the API token or recipe that
	// connects instead. The machine tells its app (Paperboat-User-* and Paperboat-Token-Name headers).
	Email, Name, TokenName string
}

type CredentialClaims struct {
	Email                  string   `json:"email,omitempty"`
	Name                   string   `json:"name,omitempty"`
	TokenName              string   `json:"token_name,omitempty"`
	Issuer                 string   `json:"iss"`
	Audience               string   `json:"aud"`
	Subject                string   `json:"sub"`
	JTI                    string   `json:"jti"`
	IssuedAt               int64    `json:"iat"`
	ExpiresAt              int64    `json:"exp"`
	Scopes                 []string `json:"scope"`
	CredentialClass        string   `json:"credential_class"`
	EnvironmentID          string   `json:"environment_id"`
	AccountID              string   `json:"account_id,omitempty"`
	WorkspaceID            string   `json:"workspace_id,omitempty"`
	ActorAccountID         string   `json:"actor_account_id,omitempty"`
	EnrollmentID           string   `json:"enrollment_id,omitempty"`
	AssignmentID           string   `json:"assignment_id,omitempty"`
	AssignmentVersion      int64    `json:"assignment_version,omitempty"`
	ConfigPath             string   `json:"config_path,omitempty"`
	ConflictRevision       string   `json:"conflict_revision,omitempty"`
	ExpectedRemoteRevision string   `json:"expected_remote_revision,omitempty"`
	WarningRevision        string   `json:"warning_revision,omitempty"`
	HelperID               string   `json:"helper_id,omitempty"`
	MachineID              string   `json:"machine_id,omitempty"`
	SourceMachineID        string   `json:"source_machine_id,omitempty"`
	TransferDirection      string   `json:"transfer_direction,omitempty"`
	UserID                 string   `json:"user_id,omitempty"`
	ActorID                string   `json:"actor_id,omitempty"`
	CLIClientSessionID     string   `json:"cli_client_session_id,omitempty"`
	DeliveryClientID       string   `json:"delivery_client_id,omitempty"`
	BrowserAttachmentID    string   `json:"browser_attachment_id,omitempty"`
	BrowserPublicKeySHA256 string   `json:"browser_public_key_sha256,omitempty"`
	SessionID              string   `json:"session_id,omitempty"`
	OperationID            string   `json:"operation_id,omitempty"`
	PreviewID              string   `json:"preview_id,omitempty"`
	OwnerSessionID         string   `json:"owner_session_id,omitempty"`
	OwnerSessionKind       string   `json:"owner_session_kind,omitempty"`
	IdempotencyKey         string   `json:"idempotency_key,omitempty"`
	RequestID              string   `json:"request_id,omitempty"`
	CorrelationID          string   `json:"correlation_id,omitempty"`
	TargetScheme           string   `json:"target_scheme,omitempty"`
	TargetAddress          string   `json:"target_address,omitempty"`
	AccessMode             string   `json:"access_mode,omitempty"`
	Endpoint               string   `json:"endpoint,omitempty"`
	LeaseDeadline          int64    `json:"lease_deadline,omitempty"`
	UserDeadline           *int64   `json:"user_deadline,omitempty"`
	LeaseETag              string   `json:"lease_etag,omitempty"`
	State                  string   `json:"state,omitempty"`
	AllocationState        string   `json:"allocation_state,omitempty"`
	EdgeState              string   `json:"edge_state,omitempty"`
	OriginState            string   `json:"origin_state,omitempty"`
	CreatedAt              int64    `json:"created_at,omitempty"`
	LastRenewedAt          int64    `json:"last_renewed_at,omitempty"`
	ExpectedGeneration     int64    `json:"expected_generation,omitempty"`
	RequestHash            string   `json:"request_hash,omitempty"`
	KeyThumbprint          string   `json:"key_thumbprint,omitempty"`
	ConnectorID            string   `json:"connector_id,omitempty"`
	ResourceKind           string   `json:"resource_kind,omitempty"`
	ResourceID             string   `json:"resource_id,omitempty"`
	RouteID                string   `json:"route_id,omitempty"`
	Protocol               string   `json:"protocol,omitempty"`
	CarrierSessionID       string   `json:"carrier_session_id,omitempty"`
	ProcessGeneration      int64    `json:"process_generation,omitempty"`
	ConfigGeneration       int64    `json:"config_generation,omitempty"`
	SessionGeneration      int64    `json:"session_generation,omitempty"`
	AssignmentGeneration   int64    `json:"assignment_generation,omitempty"`
	Method                 string   `json:"method,omitempty"`
	Host                   string   `json:"host,omitempty"`
	Path                   string   `json:"path,omitempty"`
	InstallationGeneration int64    `json:"installation_generation,omitempty"`
	EdgeNodeID             string   `json:"edge_node_id,omitempty"`
	EdgeProcessEpoch       string   `json:"edge_process_epoch,omitempty"`
	IntentID               string   `json:"intent_id,omitempty"`
	EndpointID             string   `json:"endpoint_id,omitempty"`
	PeerEndpointID         string   `json:"peer_endpoint_id,omitempty"`
	AttemptGeneration      int64    `json:"attempt_generation,omitempty"`
	NetworkGeneration      int64    `json:"network_generation,omitempty"`
	PeerRole               string   `json:"peer_role,omitempty"`
	RouteAllocation        string   `json:"route_allocation,omitempty"`
	RouteGeneration        int64    `json:"route_generation,omitempty"`
	TargetGeneration       int64    `json:"target_generation,omitempty"`
	BootID                 string   `json:"boot_id,omitempty"`
	PolicyGeneration       int64    `json:"policy_generation,omitempty"`
	AnnouncementGeneration int64    `json:"announcement_generation,omitempty"`
	InitiatorEndpointID    string   `json:"initiator_endpoint_id,omitempty"`
	ResponderEndpointID    string   `json:"responder_endpoint_id,omitempty"`
	TransferMode           string   `json:"transfer_mode,omitempty"`
	MaxBytes               int64    `json:"max_bytes,omitempty"`
	ApprovedFiles          int      `json:"approved_files,omitempty"`
	ApprovedBytes          int64    `json:"approved_bytes,omitempty"`
	RelayByteLimit         int64    `json:"relay_byte_limit,omitempty"`
	RelayCarriers          []string `json:"relay_carriers,omitempty"`
}

// CredentialVerificationCode is a finite reason returned when a signed
// credential fails verification. Consumers classify rejections through this
// type rather than parsing error strings that may change or expose inputs.
type CredentialVerificationCode string

const (
	CredentialMalformed           CredentialVerificationCode = "malformed"
	CredentialHeaderInvalid       CredentialVerificationCode = "header_invalid"
	CredentialKeyUnknown          CredentialVerificationCode = "key_unknown"
	CredentialSignatureInvalid    CredentialVerificationCode = "signature_invalid"
	CredentialClaimsInvalid       CredentialVerificationCode = "claims_invalid"
	CredentialPolicyInvalid       CredentialVerificationCode = "policy_invalid"
	CredentialClassInvalid        CredentialVerificationCode = "class_invalid"
	CredentialIssuerInvalid       CredentialVerificationCode = "issuer_invalid"
	CredentialAudienceInvalid     CredentialVerificationCode = "audience_invalid"
	CredentialScopesInvalid       CredentialVerificationCode = "scopes_invalid"
	CredentialBaseBindingsInvalid CredentialVerificationCode = "base_bindings_invalid"
	CredentialExpired             CredentialVerificationCode = "expired"
	CredentialIssuedAtInvalid     CredentialVerificationCode = "issued_at_invalid"
	CredentialTimeWindowInvalid   CredentialVerificationCode = "time_window_invalid"
	CredentialTTLInvalid          CredentialVerificationCode = "ttl_invalid"
)

type CredentialVerificationError struct{ Code CredentialVerificationCode }

func (e CredentialVerificationError) CredentialVerificationCode() CredentialVerificationCode {
	return e.Code
}

func (e CredentialVerificationError) Error() string {
	switch e.Code {
	case CredentialMalformed:
		return "credential is malformed"
	case CredentialHeaderInvalid:
		return "credential header is invalid"
	case CredentialKeyUnknown:
		return "credential key is unknown"
	case CredentialSignatureInvalid:
		return "credential signature is invalid"
	case CredentialClaimsInvalid:
		return "credential claims are invalid"
	case CredentialPolicyInvalid:
		return "credential policy is invalid"
	case CredentialClassInvalid:
		return "credential class is invalid"
	case CredentialIssuerInvalid:
		return "credential issuer is invalid"
	case CredentialAudienceInvalid:
		return "credential audience is invalid"
	case CredentialScopesInvalid:
		return "credential scopes are invalid"
	case CredentialBaseBindingsInvalid:
		return "credential base bindings are invalid"
	case CredentialExpired:
		return "credential is expired"
	case CredentialIssuedAtInvalid:
		return "credential issued-at is invalid"
	case CredentialTimeWindowInvalid:
		return "credential time window is invalid"
	case CredentialTTLInvalid:
		return "credential ttl is invalid"
	default:
		return "credential verification failed"
	}
}

var credentialPolicies = map[string]struct {
	audience string
	scopes   []string
	maxTTL   time.Duration
}{
	"helper_enrollment":             {audience: "paperboat-enrollment", scopes: []string{"helper:enroll"}, maxTTL: 10 * time.Minute},
	"helper_identity":               {audience: "paperboat-control", scopes: []string{"helper:connect", "helper:renew"}, maxTTL: time.Hour},
	"machine_control":               {audience: "paperboat-control", scopes: []string{"machine:connect", "machine:renew"}, maxTTL: time.Hour},
	"config_compare":                {audience: "paperboat-machine", scopes: []string{"config:compare"}, maxTTL: 2 * time.Minute},
	"config_sync":                   {audience: "paperboat-machine", scopes: []string{"config:pull", "config:apply", "config:report"}, maxTTL: 5 * time.Minute},
	"terminal_operation":            {audience: "paperboat-machine", maxTTL: 5 * time.Minute},
	"browser_terminal_operation":    {audience: "paperboat-machine", maxTTL: 5 * time.Minute},
	"browser_inspector_operation":   {audience: "paperboat-machine", scopes: []string{"inspector:use"}, maxTTL: 5 * time.Minute},
	"exec_operation":                {audience: "paperboat-machine", scopes: []string{"exec:operate"}, maxTTL: 5 * time.Minute},
	"ssh_operation":                 {audience: "paperboat-machine", scopes: []string{"ssh:operate"}, maxTTL: 5 * time.Minute},
	"preview_launch":                {audience: "paperboat-machine", scopes: []string{"preview:launch"}, maxTTL: 5 * time.Minute},
	"tunnel_create":                 {audience: "paperboat-machine", scopes: []string{"tunnel:create"}, maxTTL: 2 * time.Minute},
	"inbox_read":                    {audience: "paperboat-machine", scopes: []string{"inbox:read"}, maxTTL: 2 * time.Minute},
	"inbox_delete":                  {audience: "paperboat-machine", scopes: []string{"inbox:delete"}, maxTTL: 2 * time.Minute},
	"inbox_list":                    {audience: "paperboat-machine", scopes: []string{"inbox:list"}, maxTTL: 2 * time.Minute},
	"inbox_size":                    {audience: "paperboat-machine", scopes: []string{"inbox:size"}, maxTTL: 2 * time.Minute},
	"inbox_hold":                    {audience: "paperboat-machine", scopes: []string{"inbox:hold"}, maxTTL: 2 * time.Minute},
	"private_access":                {audience: "paperboat-edge", scopes: []string{"private:access"}, maxTTL: 2 * time.Minute},
	"native_private":                {audience: "paperboat-machine", scopes: []string{"private:native"}, maxTTL: 5 * time.Minute},
	"file_transfer":                 {audience: "paperboat-machine", scopes: []string{"file:transfer"}, maxTTL: 5 * time.Minute},
	machinechannel.CredentialClass:  {audience: "paperboat-machine", maxTTL: 5 * time.Minute},
	recording.CredentialClass:       {audience: "paperboat-machine", scopes: []string{recording.Scope}, maxTTL: recording.TicketLifetime},
	terminaldetails.CredentialClass: {audience: "paperboat-machine", maxTTL: terminaldetails.GrantLifetime},
}

// private_access grants use the audience for the concrete edge protocol. The
// class remains one policy so its scope and lifetime cannot drift, while the
// exact audience prevents an HTTP grant from being replayed for raw TCP (or a
// preview grant for a durable tunnel).
func credentialAudienceAllowed(class, audience, defaultAudience string) bool {
	if class != "private_access" {
		return audience == defaultAudience
	}
	switch audience {
	case "paperboat-preview-http", "paperboat-tunnel-http", "paperboat-tunnel-tcp":
		return true
	default:
		return false
	}
}

func credentialScopesAllowed(class string, scopes, fixed []string) bool {
	if class == "terminal_operation" || class == "browser_terminal_operation" {
		return len(scopes) == 1 && slices.Contains([]string{"terminal:view", "terminal:control", "terminal:operate"}, scopes[0])
	}
	if class == machinechannel.CredentialClass {
		return slices.Equal(scopes, machinechannel.Scopes(false)) || slices.Equal(scopes, machinechannel.Scopes(true))
	}
	if class == terminaldetails.CredentialClass {
		return terminaldetails.ValidScopes(scopes)
	}
	return slices.Equal(scopes, fixed)
}

// New builds a provider. maxAge is the Cache-Control max-age of the published trust document
// (cli_auth.mint_jwks_max_age); the caller always supplies it, so the value lives in one place.
func New(keys []Key, activeID string, maxAge time.Duration) (*Provider, error) {
	if maxAge <= 0 {
		return nil, errors.New("mint trust document max age must be positive")
	}
	provider := &Provider{activeID: strings.TrimSpace(activeID), keys: make(map[string]ed25519.PrivateKey), withdrawn: map[string]struct{}{}, maxAge: maxAge}
	for _, key := range keys {
		id := strings.TrimSpace(key.ID)
		if id == "" || len(key.PrivateKey) != ed25519.PrivateKeySize {
			return nil, errors.New("mint keys require a non-empty id and Ed25519 private key")
		}
		if _, exists := provider.keys[id]; exists {
			return nil, fmt.Errorf("duplicate mint key id %q", id)
		}
		provider.keys[id] = append(ed25519.PrivateKey(nil), key.PrivateKey...)
	}
	if len(provider.keys) == 0 {
		return nil, errors.New("at least one mint key is required")
	}
	if _, ok := provider.keys[provider.activeID]; !ok {
		return nil, fmt.Errorf("active mint key %q is not published", provider.activeID)
	}
	return provider, nil
}

func NewEphemeral(maxAge time.Duration) (*Provider, error) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate mint key: %w", err)
	}
	return New([]Key{{ID: "development-ephemeral", PrivateKey: privateKey}}, "development-ephemeral", maxAge)
}

// Withdraw removes signing keys from service: they stop verifying credentials at once and are
// published in withdrawn_key_ids so edges drop them. The active key cannot be withdrawn; rotate
// to another key first.
func (p *Provider) Withdraw(ids []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			return errors.New("withdrawn mint key id must not be empty")
		}
		if id == p.activeID {
			return fmt.Errorf("active mint key %q cannot be withdrawn", id)
		}
		delete(p.keys, id)
		p.withdrawn[id] = struct{}{}
	}
	return nil
}

// KeyIDs are the signing key ids this mint publishes (not withdrawn) and the one it signs with.
func (p *Provider) KeyIDs() (active string, published []string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.activeID, slices.Sorted(maps.Keys(p.keys))
}

// CheckRevocable says whether an operator may revoke id: it must be a key this mint publishes or already
// withdrew, and not the active one (clients would drop the key the mint still signs with).
func (p *Provider) CheckRevocable(id string) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	_, listed := p.keys[id]
	_, withdrawn := p.withdrawn[id]
	switch {
	case id == p.activeID:
		return fmt.Errorf("mint key %q is the active signing key; rotate to another key first", id)
	case !listed && !withdrawn:
		return fmt.Errorf("mint key %q is not a known signing key", id)
	}
	return nil
}

// ParseKeys accepts entries in the form kid:base64url(ed25519-seed-or-private-key).
func ParseKeys(specs []string, activeID string, maxAge time.Duration) (*Provider, error) {
	keys := make([]Key, 0, len(specs))
	for _, spec := range specs {
		id, encoded, ok := strings.Cut(strings.TrimSpace(spec), ":")
		if !ok {
			return nil, errors.New("mint signing keys must use kid:base64url format")
		}
		raw, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode mint key %q: %w", id, err)
		}
		if len(raw) == ed25519.SeedSize {
			raw = ed25519.NewKeyFromSeed(raw)
		}
		keys = append(keys, Key{ID: id, PrivateKey: ed25519.PrivateKey(raw)})
	}
	return New(keys, activeID, maxAge)
}

func (p *Provider) Sign(input ProofInput) (string, error) {
	if strings.TrimSpace(input.Issuer) == "" || strings.TrimSpace(input.EnvironmentID) == "" || strings.TrimSpace(input.UserID) == "" || strings.TrimSpace(input.CLIClientSessionID) == "" || strings.TrimSpace(input.JTI) == "" || strings.TrimSpace(input.Nonce) == "" {
		return "", errors.New("mint proof claims are incomplete")
	}
	issuedAt := input.IssuedAt.UTC()
	expiresAt := input.ExpiresAt.UTC()
	if !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > MaxProofTTL {
		return "", errors.New("mint proof lifetime must be positive and at most five minutes")
	}
	return p.signClaims(ProofType, map[string]any{
		"iss": input.Issuer, "aud": "t3-env:" + input.EnvironmentID, "sub": input.UserID,
		"jti": input.JTI, "iat": issuedAt.Unix(), "exp": expiresAt.Unix(),
		"environmentId": input.EnvironmentID, "clientSessionId": input.CLIClientSessionID,
		"nonce": input.Nonce, "scope": []string{ProofScope},
	})
}

func (p *Provider) SignHealth(input ProofInput) (string, error) {
	if strings.TrimSpace(input.Issuer) == "" || strings.TrimSpace(input.EnvironmentID) == "" || strings.TrimSpace(input.UserID) == "" || strings.TrimSpace(input.CLIClientSessionID) == "" || strings.TrimSpace(input.JTI) == "" || strings.TrimSpace(input.Nonce) == "" {
		return "", errors.New("health proof claims are incomplete")
	}
	issuedAt := input.IssuedAt.UTC()
	expiresAt := input.ExpiresAt.UTC()
	if !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > MaxProofTTL {
		return "", errors.New("health proof lifetime must be positive and at most five minutes")
	}
	return p.signClaims(HealthType, map[string]any{
		"iss": input.Issuer, "aud": "t3-env:" + input.EnvironmentID, "sub": input.UserID,
		"jti": input.JTI, "iat": issuedAt.Unix(), "exp": expiresAt.Unix(),
		"environmentId": input.EnvironmentID, "clientSessionId": input.CLIClientSessionID,
		"nonce": input.Nonce, "scope": []string{HealthScope},
	})
}

// MachineEventsAnswer is one answer to a held machine-event wait: the topics that moved, or none.
type MachineEventsAnswer struct {
	Issuer    string
	MachineID string
	// RequestSHA256 is the lowercase hex SHA-256 of the request body the answer belongs to.
	RequestSHA256 string
	// Topics maps each moved topic to its new generation; nil or empty means "unchanged".
	Topics   map[string]int64
	IssuedAt time.Time
}

// SignMachineEvents signs an answer to a machine-event wait. Every answer is signed, the unchanged one
// included, so a client can tell an authentic "nothing changed" from a dropped or forged one. The
// request hash binds the answer to the request that asked for it.
func (p *Provider) SignMachineEvents(input MachineEventsAnswer) (string, error) {
	if strings.TrimSpace(input.Issuer) == "" || strings.TrimSpace(input.MachineID) == "" || !validPreviewLaunchHash(input.RequestSHA256) || input.IssuedAt.IsZero() {
		return "", errors.New("machine event answer claims are incomplete")
	}
	kind := "unchanged"
	topics := input.Topics
	if len(topics) > 0 {
		kind = "changed"
	} else {
		topics = map[string]int64{}
	}
	issuedAt := input.IssuedAt.UTC()
	return p.signClaims(MachineEventsType, map[string]any{
		"iss": input.Issuer, "aud": "machine:" + input.MachineID, "sub": input.MachineID,
		"iat": issuedAt.Unix(), "exp": issuedAt.Add(MachineEventsAnswerLifetime).Unix(),
		"request_sha256": input.RequestSHA256, "kind": kind, "topics": topics,
	})
}

func (p *Provider) SignRevocation(input RevocationInput) (string, error) {
	if strings.TrimSpace(input.Issuer) == "" || strings.TrimSpace(input.EnvironmentID) == "" || strings.TrimSpace(input.UserID) == "" || strings.TrimSpace(input.CLIClientSessionID) == "" || strings.TrimSpace(input.JTI) == "" || strings.TrimSpace(input.Nonce) == "" || strings.TrimSpace(input.Reason) == "" || len(input.SessionIDs) == 0 {
		return "", errors.New("revocation proof claims are incomplete")
	}
	issuedAt := input.IssuedAt.UTC()
	expiresAt := input.ExpiresAt.UTC()
	if !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > MaxProofTTL {
		return "", errors.New("revocation proof lifetime must be positive and at most five minutes")
	}
	return p.signClaims(RevokeType, map[string]any{
		"iss": input.Issuer, "aud": "t3-env:" + input.EnvironmentID, "sub": input.UserID,
		"jti": input.JTI, "iat": issuedAt.Unix(), "exp": expiresAt.Unix(),
		"environmentId": input.EnvironmentID, "clientSessionId": input.CLIClientSessionID,
		"nonce": input.Nonce, "scope": []string{RevokeScope}, "sessionIds": input.SessionIDs,
		"reason": input.Reason,
	})
}

func (p *Provider) SignCredential(input CredentialInput) (string, error) {
	policy, ok := credentialPolicies[input.CredentialClass]
	issuedAt, expiresAt := input.IssuedAt.UTC(), input.ExpiresAt.UTC()
	if !ok || input.Issuer == "" || input.Subject == "" || input.JTI == "" || input.EnvironmentID == "" || !credentialAudienceAllowed(input.CredentialClass, input.Audience, policy.audience) || !credentialScopesAllowed(input.CredentialClass, input.Scopes, policy.scopes) || !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > policy.maxTTL {
		return "", errors.New("credential claims are invalid")
	}
	claims := map[string]any{"iss": input.Issuer, "aud": input.Audience, "sub": input.Subject, "jti": input.JTI, "iat": issuedAt.Unix(), "exp": expiresAt.Unix(), "scope": input.Scopes, "credential_class": input.CredentialClass, "environment_id": input.EnvironmentID}
	if processCredentialClass(input.CredentialClass) || input.CredentialClass == "native_private" || input.CredentialClass == "file_transfer" && input.SourceMachineID == "" {
		if !validProcessContext(input.CredentialClass, input.Scopes, input.WorkspaceID, input.ActorAccountID, input.UserID) {
			return "", errors.New("verified process workspace and actor are required")
		}
		claims["workspace_id"], claims["actor_account_id"] = input.WorkspaceID, input.ActorAccountID
	}
	switch input.CredentialClass {
	case "helper_enrollment":
		// account_id is the account the enrolled machine belongs to: the elevated installer pins it against the
		// managed SSH CA set's owner_account_id.
		if input.EnrollmentID == "" || input.AccountID == "" {
			return "", errors.New("enrollment binding is required")
		}
		claims["enrollment_id"], claims["account_id"] = input.EnrollmentID, input.AccountID
	case "helper_identity":
		if input.HelperID == "" || input.MachineID == "" || input.KeyThumbprint == "" {
			return "", errors.New("helper identity bindings are required")
		}
		claims["helper_id"], claims["machine_id"], claims["key_thumbprint"] = input.HelperID, input.MachineID, input.KeyThumbprint
	case "machine_control":
		if input.UserID == "" || input.MachineID == "" || input.KeyThumbprint == "" || input.InstallationGeneration < 1 || input.SessionGeneration < 1 {
			return "", errors.New("machine control bindings are required")
		}
		claims["user_id"], claims["machine_id"], claims["key_thumbprint"], claims["installation_generation"], claims["session_generation"] = input.UserID, input.MachineID, input.KeyThumbprint, input.InstallationGeneration, input.SessionGeneration
	case "config_compare":
		if input.EnvironmentID == "" || input.MachineID == "" || input.InstallationGeneration < 1 || input.AccountID == "" || input.UserID != input.AccountID || input.AssignmentID == "" || input.AssignmentVersion < 1 || input.ConfigPath == "" || input.ConflictRevision == "" || input.ExpectedRemoteRevision == "" || !ValidOperationID(input.OperationID) {
			return "", errors.New("config compare bindings are required")
		}
		if input.SourceMachineID == "" || input.CLIClientSessionID == "" || input.BrowserPublicKeySHA256 != "" {
			return "", errors.New("native config compare bindings are required")
		}
		claims["machine_id"], claims["installation_generation"], claims["account_id"], claims["user_id"] = input.MachineID, input.InstallationGeneration, input.AccountID, input.UserID
		claims["assignment_id"], claims["assignment_version"], claims["config_path"], claims["conflict_revision"], claims["expected_remote_revision"] = input.AssignmentID, input.AssignmentVersion, input.ConfigPath, input.ConflictRevision, input.ExpectedRemoteRevision
		claims["operation_id"] = input.OperationID
		claims["source_machine_id"], claims["cli_client_session_id"] = input.SourceMachineID, input.CLIClientSessionID

	case "config_sync":
		if input.MachineID == "" || input.InstallationGeneration < 1 || input.AssignmentID == "" || input.WarningRevision == "" {
			return "", errors.New("config sync bindings are required")
		}
		claims["machine_id"], claims["installation_generation"], claims["assignment_id"], claims["warning_revision"] = input.MachineID, input.InstallationGeneration, input.AssignmentID, input.WarningRevision
	case "terminal_operation":
		shared := input.Scopes[0] != "terminal:operate"
		if input.MachineID == "" || input.UserID == "" || input.CLIClientSessionID == "" || input.SessionID == "" || (shared && (input.AssignmentID == "" || input.AccountID == "" || input.AccountID != input.UserID || input.ExpectedGeneration < 1)) {
			return "", errors.New("machine access bindings are required")
		}
		claims["machine_id"], claims["user_id"], claims["cli_client_session_id"], claims["session_id"] = input.MachineID, input.UserID, input.CLIClientSessionID, input.SessionID
		if input.RequestHash != "" {
			if shared {
				return "", errors.New("a shared terminal credential names one session")
			}
			claims["request_hash"] = input.RequestHash
		}
		if shared {
			claims["account_id"] = input.AccountID
			claims["expected_generation"] = input.ExpectedGeneration
		}
		if input.AssignmentID != "" {
			claims["assignment_id"] = input.AssignmentID
		}
		if input.SourceMachineID != "" {
			claims["source_machine_id"] = input.SourceMachineID
		}
	case "browser_terminal_operation":
		if input.MachineID == "" || input.UserID == "" || input.AccountID != input.UserID || input.SessionID == "" || input.BrowserAttachmentID == "" || !validBrowserKeyDigest(input.BrowserPublicKeySHA256) || input.ExpectedGeneration < 1 || input.PolicyGeneration < 1 || input.CLIClientSessionID != "" || input.SourceMachineID != "" {
			return "", errors.New("browser terminal bindings are required")
		}
		claims["machine_id"], claims["user_id"], claims["account_id"], claims["session_id"] = input.MachineID, input.UserID, input.AccountID, input.SessionID
		claims["browser_attachment_id"], claims["expected_generation"], claims["policy_generation"] = input.BrowserAttachmentID, input.ExpectedGeneration, input.PolicyGeneration
		claims["browser_public_key_sha256"] = input.BrowserPublicKeySHA256
	case "browser_inspector_operation", machinechannel.CredentialClass:
		// A console inspector or machine channel: no terminal session. Every request on an inspector
		// channel still carries a per-action inspector grant the machine re-verifies.
		if input.MachineID == "" || input.UserID == "" || input.AccountID != input.UserID || input.BrowserAttachmentID == "" || !validBrowserKeyDigest(input.BrowserPublicKeySHA256) || input.SessionID != "" || input.ExpectedGeneration != 0 || input.PolicyGeneration != 0 || input.CLIClientSessionID != "" || input.SourceMachineID != "" {
			return "", errors.New("browser channel bindings are required")
		}
		claims["machine_id"], claims["user_id"], claims["account_id"] = input.MachineID, input.UserID, input.AccountID
		claims["browser_attachment_id"], claims["browser_public_key_sha256"] = input.BrowserAttachmentID, input.BrowserPublicKeySHA256
	case terminaldetails.CredentialClass:
		if !validTerminalDetails(input.MachineID, input.UserID, input.AccountID, input.AssignmentID, input.RequestHash) || input.SessionID != "" || input.BrowserAttachmentID != "" {
			return "", errors.New("terminal details bindings are required")
		}
		claims["machine_id"], claims["user_id"], claims["account_id"] = input.MachineID, input.UserID, input.AccountID
		claims["assignment_id"], claims["request_hash"] = input.AssignmentID, input.RequestHash
	case recording.CredentialClass:
		if !validRecordingReplay(input.MachineID, input.UserID, input.AccountID, input.WorkspaceID, input.ResourceKind, input.ResourceID, input.CLIClientSessionID, input.BrowserAttachmentID, input.BrowserPublicKeySHA256) || input.SessionID != "" || input.SourceMachineID != "" {
			return "", errors.New("recording replay bindings are required")
		}
		claims["machine_id"], claims["user_id"], claims["account_id"], claims["workspace_id"] = input.MachineID, input.UserID, input.AccountID, input.WorkspaceID
		claims["resource_kind"], claims["resource_id"] = input.ResourceKind, input.ResourceID
		if input.BrowserAttachmentID != "" {
			claims["browser_attachment_id"], claims["browser_public_key_sha256"] = input.BrowserAttachmentID, input.BrowserPublicKeySHA256
		} else {
			claims["cli_client_session_id"] = input.CLIClientSessionID
		}
	case "exec_operation":
		if input.MachineID == "" || input.UserID == "" || input.CLIClientSessionID == "" || !ValidOperationID(input.OperationID) {
			return "", errors.New("exec operation bindings are required")
		}
		claims["machine_id"], claims["source_machine_id"], claims["user_id"], claims["cli_client_session_id"], claims["operation_id"] = input.MachineID, input.SourceMachineID, input.UserID, input.CLIClientSessionID, input.OperationID
		if input.AssignmentID != "" {
			claims["assignment_id"] = input.AssignmentID
		}
	case "ssh_operation":
		if input.MachineID == "" || input.SourceMachineID == "" || input.UserID == "" || input.CLIClientSessionID == "" || !ValidOperationID(input.OperationID) {
			return "", errors.New("ssh operation bindings are required")
		}
		claims["machine_id"], claims["source_machine_id"], claims["user_id"], claims["cli_client_session_id"], claims["operation_id"] = input.MachineID, input.SourceMachineID, input.UserID, input.CLIClientSessionID, input.OperationID
		if input.AssignmentID != "" {
			claims["assignment_id"] = input.AssignmentID
		}
	case "inbox_read", "inbox_delete", "inbox_list", "inbox_size", "inbox_hold":
		if err := validateInboxInput(input.CredentialClass, input.AccountID, input.MachineID, input.UserID, input.ActorID, input.Subject, input.OperationID, input.ResourceKind, input.ResourceID, input.IdempotencyKey, input.RequestID, input.CorrelationID); err != nil {
			return "", errors.New("inbox bindings are required")
		}
		claims["account_id"], claims["machine_id"], claims["user_id"], claims["actor_id"] = input.AccountID, input.MachineID, input.UserID, input.ActorID
		claims["operation_id"], claims["resource_kind"], claims["resource_id"] = input.OperationID, input.ResourceKind, input.ResourceID
		claims["request_id"], claims["correlation_id"] = input.RequestID, input.CorrelationID
		if input.CredentialClass == "inbox_delete" {
			claims["idempotency_key"] = input.IdempotencyKey
		}
		if input.CredentialClass == "inbox_hold" {
			if !validInboxHold(input.SessionID, input.DeliveryClientID, input.TransferMode, input.MaxBytes) {
				return "", errors.New("inbox hold bindings are required")
			}
			claims["session_id"], claims["delivery_client_id"] = input.SessionID, input.DeliveryClientID
			claims["transfer_mode"], claims["max_bytes"] = input.TransferMode, input.MaxBytes
		}
	case "tunnel_create":
		if !validTunnelCreate(input.AccountID, input.UserID, input.ActorID, input.Subject, input.MachineID, input.OperationID, input.IdempotencyKey, input.RequestHash, input.RequestID, input.CorrelationID) {
			return "", errors.New("tunnel create bindings are required")
		}
		claims["account_id"], claims["machine_id"], claims["user_id"], claims["actor_id"] = input.AccountID, input.MachineID, input.UserID, input.ActorID
		claims["operation_id"], claims["idempotency_key"], claims["request_hash"] = input.OperationID, input.IdempotencyKey, input.RequestHash
		claims["request_id"], claims["correlation_id"] = input.RequestID, input.CorrelationID
	case "preview_launch":
		if err := validatePreviewLaunchInput(input); err != nil {
			return "", errors.New("preview launch bindings are required")
		}
		claims["account_id"], claims["machine_id"], claims["user_id"], claims["actor_id"] = input.AccountID, input.MachineID, input.UserID, input.ActorID
		claims["owner_session_kind"] = input.OwnerSessionKind
		claims["preview_id"], claims["owner_session_id"], claims["operation_id"] = input.PreviewID, input.OwnerSessionID, input.OperationID
		claims["target_scheme"], claims["target_address"], claims["access_mode"] = input.TargetScheme, input.TargetAddress, input.AccessMode
		claims["endpoint"], claims["lease_deadline"], claims["lease_etag"] = input.Endpoint, input.LeaseDeadline.UTC().Unix(), input.LeaseETag
		claims["state"], claims["allocation_state"], claims["edge_state"], claims["origin_state"] = input.State, input.AllocationState, input.EdgeState, input.OriginState
		claims["created_at"], claims["last_renewed_at"] = input.CreatedAt.UTC().Unix(), input.LastRenewedAt.UTC().Unix()
		claims["expected_generation"], claims["request_hash"] = input.ExpectedGeneration, input.RequestHash
		claims["idempotency_key"], claims["request_id"], claims["correlation_id"] = input.IdempotencyKey, input.RequestID, input.CorrelationID
		if input.UserDeadline != nil {
			value := input.UserDeadline.UTC().Unix()
			claims["user_deadline"] = value
		}
	case "private_access":
		if err := validatePrivateAccessInput(input); err != nil {
			return "", errors.New("private access bindings are required")
		}
		claims["account_id"], claims["user_id"], claims["machine_id"], claims["session_id"] = input.AccountID, input.UserID, input.MachineID, input.SessionID
		claims["resource_kind"], claims["resource_id"], claims["route_id"], claims["protocol"] = input.ResourceKind, input.ResourceID, input.RouteID, input.Protocol
		claims["operation_id"], claims["connector_id"], claims["route_generation"] = input.OperationID, input.ConnectorID, input.RouteGeneration
		claims["carrier_session_id"], claims["process_generation"], claims["config_generation"] = input.CarrierSessionID, input.ProcessGeneration, input.ConfigGeneration
		claims["installation_generation"], claims["session_generation"], claims["assignment_generation"] = input.InstallationGeneration, input.SessionGeneration, input.AssignmentGeneration
		claims["edge_node_id"], claims["edge_process_epoch"] = input.EdgeNodeID, input.EdgeProcessEpoch
		claims["method"], claims["host"], claims["path"] = input.Method, input.Host, input.Path
		claims["idempotency_key"], claims["request_id"], claims["correlation_id"] = input.IdempotencyKey, input.RequestID, input.CorrelationID
		claims["access_mode"], claims["request_hash"] = input.AccessMode, input.RequestHash
	case "native_private":
		if nativeFencedKind(input.ResourceKind) {
			claims["installation_generation"], claims["boot_id"], claims["policy_generation"], claims["announcement_generation"] = input.InstallationGeneration, input.BootID, input.PolicyGeneration, input.AnnouncementGeneration
		}
		if validateNativePrivateInput(input) != nil {
			return "", errors.New("native private bindings are required")
		}
		for name, value := range map[string]string{"email": input.Email, "name": input.Name, "token_name": input.TokenName} {
			if value != "" {
				claims[name] = value
			}
		}
		claims["account_id"], claims["machine_id"], claims["user_id"], claims["operation_id"] = input.AccountID, input.MachineID, input.UserID, input.OperationID
		claims["cli_client_session_id"], claims["assignment_id"] = input.CLIClientSessionID, input.AssignmentID
		claims["resource_kind"], claims["resource_id"], claims["route_id"], claims["protocol"] = input.ResourceKind, input.ResourceID, input.RouteID, input.Protocol
		claims["expected_generation"], claims["route_generation"], claims["target_generation"] = input.ExpectedGeneration, input.RouteGeneration, input.TargetGeneration
		claims["target_scheme"], claims["target_address"] = input.TargetScheme, input.TargetAddress
	case "file_transfer":
		if !validFileTransferApproval(input.RequestID, input.IdempotencyKey, input.RequestHash, input.ApprovedFiles, input.ApprovedBytes) {
			return "", errors.New("file transfer approval bindings are invalid")
		}
		if input.RequestID != "" {
			claims["request_id"], claims["idempotency_key"], claims["request_hash"] = input.RequestID, input.IdempotencyKey, input.RequestHash
			claims["approved_files"], claims["approved_bytes"] = input.ApprovedFiles, input.ApprovedBytes
		}
		if input.MachineID == "" || input.UserID == "" || input.CLIClientSessionID == "" || !validFileSource(input.SourceMachineID, input.TransferDirection, input.TransferMode, input.OperationID, input.MaxBytes) {
			return "", errors.New("machine transfer bindings are required")
		}
		if input.TransferDirection == "receive" {
			claims["transfer_direction"] = input.TransferDirection
		} else if input.TransferDirection != "" {
			if input.TransferDirection != "send" {
				return "", errors.New("file transfer direction is invalid")
			}
			claims["transfer_direction"] = input.TransferDirection
			claims["operation_id"] = input.OperationID
		}
		// No mode is today's credential (an undeclared send, or a destination that predates modes).
		if input.TransferMode != "" || input.MaxBytes != 0 {
			if !validTransferMode(input.TransferMode, input.MaxBytes) {
				return "", errors.New("file transfer mode bindings are invalid")
			}
			claims["transfer_mode"] = input.TransferMode
			if input.MaxBytes > 0 {
				claims["max_bytes"] = input.MaxBytes
			}
		}
		claims["machine_id"], claims["source_machine_id"], claims["user_id"], claims["cli_client_session_id"] = input.MachineID, input.SourceMachineID, input.UserID, input.CLIClientSessionID
		if input.AssignmentID != "" {
			claims["assignment_id"] = input.AssignmentID
		}
		if input.SessionID != "" {
			claims["session_id"] = input.SessionID
		}
		if input.DeliveryClientID != "" {
			// A spool for an app is keyed by its delivery session; the claim names who may collect it.
			if input.SessionID == "" || input.DeliveryClientID == input.CLIClientSessionID {
				return "", errors.New("app delivery bindings are invalid")
			}
			claims["delivery_client_id"] = input.DeliveryClientID
		}
	}
	return p.signClaims("paperboat-credential+jwt", claims)
}

func (p *Provider) VerifyCredential(token, expectedIssuer, expectedClass string, now time.Time) (CredentialClaims, error) {
	return p.verifyCredential(token, expectedIssuer, expectedClass, now, 0, false)
}

// VerifyAdmittedCredential verifies signature, issuer, class and exact bindings
// for an independently admitted connection. It never authorizes new admission.
func (p *Provider) VerifyAdmittedCredential(token, issuer, class string, now time.Time) (CredentialClaims, error) {
	return p.verifyCredential(token, issuer, class, now, 0, true)
}

func (p *Provider) VerifyCredentialWithExpiryGrace(token, expectedIssuer, expectedClass string, now time.Time, expiryGrace time.Duration) (CredentialClaims, error) {
	if expiryGrace <= 0 {
		return CredentialClaims{}, errors.New("credential expiry grace is invalid")
	}
	return p.verifyCredential(token, expectedIssuer, expectedClass, now, expiryGrace, false)
}

func (p *Provider) verifyCredential(token, expectedIssuer, expectedClass string, now time.Time, expiryGrace time.Duration, admitted bool) (CredentialClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialMalformed}
	}
	headerBytes, err := base64url.Decode(parts[0])
	if err != nil {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialMalformed}
	}
	var header struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	if strictCredentialJSON(headerBytes, &header) != nil || header.Algorithm != "EdDSA" || header.Type != "paperboat-credential+jwt" || header.KeyID == "" {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialHeaderInvalid}
	}
	p.mu.RLock()
	privateKey, ok := p.keys[header.KeyID]
	p.mu.RUnlock()
	if !ok {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialKeyUnknown}
	}
	signature, err := base64url.Decode(parts[2])
	if err != nil || !ed25519.Verify(privateKey.Public().(ed25519.PublicKey), []byte(parts[0]+"."+parts[1]), signature) {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialSignatureInvalid}
	}
	payload, err := base64url.Decode(parts[1])
	if err != nil {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialMalformed}
	}
	var claims CredentialClaims
	if strictCredentialJSON(payload, &claims) != nil {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
	}
	policy, ok := credentialPolicies[expectedClass]
	current := now.UTC().Unix()
	switch {
	case !ok:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialPolicyInvalid}
	case claims.CredentialClass != expectedClass:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialClassInvalid}
	case claims.Issuer != expectedIssuer:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialIssuerInvalid}
	case !credentialAudienceAllowed(expectedClass, claims.Audience, policy.audience):
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialAudienceInvalid}
	case !credentialScopesAllowed(expectedClass, claims.Scopes, policy.scopes):
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialScopesInvalid}
	case claims.Subject == "" || claims.JTI == "" || claims.EnvironmentID == "":
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialBaseBindingsInvalid}
	case !admitted && claims.ExpiresAt <= current-int64(expiryGrace/time.Second):
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialExpired}
	case claims.IssuedAt > current+60:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialIssuedAtInvalid}
	case claims.ExpiresAt <= claims.IssuedAt:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialTimeWindowInvalid}
	case time.Duration(claims.ExpiresAt-claims.IssuedAt)*time.Second > policy.maxTTL:
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialTTLInvalid}
	}
	if (processCredentialClass(expectedClass) || expectedClass == "native_private" || expectedClass == "file_transfer" && claims.SourceMachineID == "") && !validProcessContext(expectedClass, claims.Scopes, claims.WorkspaceID, claims.ActorAccountID, claims.UserID) {
		return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
	}
	switch expectedClass {
	case "helper_enrollment":
		if claims.EnrollmentID == "" || claims.AccountID == "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "helper_identity":
		if claims.HelperID == "" || claims.MachineID == "" || claims.KeyThumbprint == "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "machine_control":
		if claims.UserID == "" || claims.MachineID == "" || claims.KeyThumbprint == "" || claims.InstallationGeneration < 1 || claims.SessionGeneration < 1 {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "config_compare":
		if claims.EnvironmentID == "" || claims.MachineID == "" || claims.InstallationGeneration < 1 || claims.AccountID == "" || claims.UserID != claims.AccountID || claims.AssignmentID == "" || claims.AssignmentVersion < 1 || claims.ConfigPath == "" || claims.ConflictRevision == "" || claims.ExpectedRemoteRevision == "" || !ValidOperationID(claims.OperationID) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
		if claims.SourceMachineID == "" || claims.CLIClientSessionID == "" || claims.BrowserPublicKeySHA256 != "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}

	case "config_sync":
		if claims.MachineID == "" || claims.InstallationGeneration < 1 || claims.AssignmentID == "" || claims.WarningRevision == "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "terminal_operation":
		if claims.MachineID == "" || claims.UserID == "" || claims.CLIClientSessionID == "" || claims.SessionID == "" || (claims.Scopes[0] != "terminal:operate" && claims.AssignmentID == "") {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "browser_terminal_operation":
		if claims.MachineID == "" || claims.UserID == "" || claims.AccountID != claims.UserID || claims.SessionID == "" || claims.BrowserAttachmentID == "" || !validBrowserKeyDigest(claims.BrowserPublicKeySHA256) || claims.ExpectedGeneration < 1 || claims.PolicyGeneration < 1 || claims.CLIClientSessionID != "" || claims.SourceMachineID != "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "browser_inspector_operation", machinechannel.CredentialClass:
		if claims.MachineID == "" || claims.UserID == "" || claims.AccountID != claims.UserID || claims.BrowserAttachmentID == "" || !validBrowserKeyDigest(claims.BrowserPublicKeySHA256) || claims.SessionID != "" || claims.ExpectedGeneration != 0 || claims.PolicyGeneration != 0 || claims.CLIClientSessionID != "" || claims.SourceMachineID != "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case terminaldetails.CredentialClass:
		if !validTerminalDetails(claims.MachineID, claims.UserID, claims.AccountID, claims.AssignmentID, claims.RequestHash) || claims.SessionID != "" || claims.BrowserAttachmentID != "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case recording.CredentialClass:
		if !validRecordingReplay(claims.MachineID, claims.UserID, claims.AccountID, claims.WorkspaceID, claims.ResourceKind, claims.ResourceID, claims.CLIClientSessionID, claims.BrowserAttachmentID, claims.BrowserPublicKeySHA256) || claims.SessionID != "" || claims.SourceMachineID != "" {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "exec_operation":
		if claims.MachineID == "" || claims.UserID == "" || claims.CLIClientSessionID == "" || !ValidOperationID(claims.OperationID) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "ssh_operation":
		if claims.MachineID == "" || claims.SourceMachineID == "" || claims.UserID == "" || claims.CLIClientSessionID == "" || !ValidOperationID(claims.OperationID) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "inbox_read", "inbox_delete", "inbox_list", "inbox_size", "inbox_hold":
		if err := validateInboxInput(claims.CredentialClass, claims.AccountID, claims.MachineID, claims.UserID, claims.ActorID, claims.Subject, claims.OperationID, claims.ResourceKind, claims.ResourceID, claims.IdempotencyKey, claims.RequestID, claims.CorrelationID); err != nil || claims.CredentialClass == "inbox_hold" && !validInboxHold(claims.SessionID, claims.DeliveryClientID, claims.TransferMode, claims.MaxBytes) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "tunnel_create":
		if !validTunnelCreate(claims.AccountID, claims.UserID, claims.ActorID, claims.Subject, claims.MachineID, claims.OperationID, claims.IdempotencyKey, claims.RequestHash, claims.RequestID, claims.CorrelationID) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "preview_launch":
		if err := validatePreviewLaunchClaims(claims); err != nil {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "private_access":
		if err := validatePrivateAccessClaims(claims); err != nil {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "native_private":
		if validateNativePrivateClaims(claims) != nil {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	case "file_transfer":
		if !validFileTransferApproval(claims.RequestID, claims.IdempotencyKey, claims.RequestHash, claims.ApprovedFiles, claims.ApprovedBytes) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
		if claims.MachineID == "" || claims.UserID == "" || claims.CLIClientSessionID == "" || !validFileSource(claims.SourceMachineID, claims.TransferDirection, claims.TransferMode, claims.OperationID, claims.MaxBytes) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
		if (claims.TransferMode != "" || claims.MaxBytes != 0) && !validTransferMode(claims.TransferMode, claims.MaxBytes) {
			return CredentialClaims{}, CredentialVerificationError{Code: CredentialClaimsInvalid}
		}
	}
	return claims, nil
}

// Approval is absent for own-machine transfers. Team transfers bind the exact
// Inbox request, native batch ID and canonical manifest SHA-256 together.
// TransferModeAutomatic sends any path, hosted relays included, bounded by MaxBytes;
// TransferModeUnlimited has no bound and never uses a Paperboat-hosted relay.
const (
	TransferModeAutomatic = "automatic"
	TransferModeUnlimited = "unlimited"
)

func validTransferMode(mode string, maxBytes int64) bool {
	switch mode {
	case TransferModeAutomatic:
		return maxBytes > 0
	case TransferModeUnlimited:
		return maxBytes == 0
	default:
		return false
	}
}

func validFileTransferApproval(requestID, batchID, digest string, files int, size int64) bool {
	if requestID == "" && batchID == "" && digest == "" {
		return files == 0 && size == 0
	}
	return files > 0 && size >= 0 && validFileTransferID(requestID, 256) && validFileTransferID(batchID, 128) && validPreviewLaunchHash(digest)
}

func validFileTransferID(value string, maximum int) bool {
	if len(value) == 0 || len(value) > maximum {
		return false
	}
	for i, r := range value {
		alphanumeric := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alphanumeric && (i == 0 || r != '_' && r != '.' && r != ':' && r != '-') {
			return false
		}
	}
	return true
}

func validatePreviewLaunchInput(input CredentialInput) error {
	if input.AccountID == "" || input.MachineID == "" || input.UserID == "" || input.ActorID == "" || input.PreviewID == "" || input.OwnerSessionID == "" || !validPreviewOwnerSessionKind(input.OwnerSessionKind) || !ValidOperationID(input.OperationID) {
		return errors.New("identity bindings are incomplete")
	}
	if input.Subject != input.UserID || !validCredentialBindingID(input.AccountID) || !validCredentialBindingID(input.ActorID) || !validCredentialBindingID(input.MachineID) || !validCredentialBindingID(input.PreviewID) || !validCredentialBindingID(input.OwnerSessionID) {
		return errors.New("identity bindings are invalid")
	}
	if !validPreviewLaunchTrace(input.IdempotencyKey, 1, 256) || !validPreviewLaunchTrace(input.RequestID, 3, 128) || !validPreviewLaunchTrace(input.CorrelationID, 3, 128) {
		return errors.New("trace bindings are invalid")
	}
	if input.TargetScheme != "http" && input.TargetScheme != "https" && input.TargetScheme != "h2c" && input.TargetScheme != "unix" && input.TargetScheme != "tcp" && input.TargetScheme != "file" {
		return errors.New("target scheme is invalid")
	}
	if input.TargetAddress == "" || len(input.TargetAddress) > 512 || strings.ContainsAny(input.TargetAddress, "\r\n") || (input.AccessMode != "public" && input.AccessMode != "private" && input.AccessMode != "team") {
		return errors.New("target binding is invalid")
	}
	if input.Endpoint == "" || !strings.HasPrefix(input.Endpoint, "https://") || strings.ContainsAny(input.Endpoint, "\r\n") {
		return errors.New("endpoint binding is invalid")
	}
	if input.LeaseDeadline.IsZero() || !input.LeaseDeadline.After(input.IssuedAt.UTC()) || input.UserDeadline != nil && (input.UserDeadline.IsZero() || input.UserDeadline.Before(input.IssuedAt.UTC()) || input.UserDeadline.Before(input.LeaseDeadline)) {
		return errors.New("lease deadline binding is invalid")
	}
	if input.CreatedAt.IsZero() || input.LastRenewedAt.IsZero() || input.LastRenewedAt.Before(input.CreatedAt) || input.CreatedAt.After(input.LeaseDeadline) {
		return errors.New("lease timestamps are invalid")
	}
	if input.ExpectedGeneration < 1 || !validPreviewLaunchETag(input.LeaseETag, input.PreviewID, input.ExpectedGeneration) {
		return errors.New("lease generation binding is invalid")
	}
	if !validPreviewLaunchHash(input.RequestHash) {
		return errors.New("request hash binding is invalid")
	}
	if !validPreviewLaunchState(input.State, input.AllocationState, input.EdgeState, input.OriginState) {
		return errors.New("lease state binding is invalid")
	}
	return nil
}

// InboxResourceKind is the resource_kind claim of the credentials that read, delete or hold one Inbox file;
// InboxListResourceKind is the one of a listing, whose resource_id is the machine.
const (
	InboxResourceKind     = "inbox_file"
	InboxListResourceKind = "inbox"
)

// validInboxHold: an inbox_hold credential names the delivery the machine keeps the file under, the one app that may
// collect it, and the largest file it may keep (an Automatic send, like every send without a chosen mode).
func validInboxHold(deliveryID, appID, mode string, maxBytes int64) bool {
	return validCredentialBindingID(deliveryID) && validCredentialBindingID(appID) && mode == TransferModeAutomatic && validTransferMode(mode, maxBytes)
}

// validateInboxInput checks the bindings every inbox credential shares (inbox_read, inbox_delete, inbox_list, inbox_size, inbox_hold): one
// machine, one actor on one account, one operation, one file (the machine itself for a listing);
// deletes also carry the caller's idempotency key.
func validateInboxInput(class, accountID, machineID, userID, actorID, subject, operationID, resourceKind, resourceID, idempotencyKey, requestID, correlationID string) error {
	wantKind := InboxResourceKind
	if class == "inbox_list" {
		wantKind = InboxListResourceKind
	}
	if accountID == "" || machineID == "" || userID == "" || actorID == "" || !ValidOperationID(operationID) || resourceKind != wantKind || resourceID == "" || class == "inbox_list" && resourceID != machineID {
		return errors.New("identity bindings are incomplete")
	}
	if subject != userID || !validCredentialBindingID(accountID) || !validCredentialBindingID(actorID) || !validCredentialBindingID(machineID) || !validCredentialBindingID(resourceID) {
		return errors.New("identity bindings are invalid")
	}
	if !validPreviewLaunchTrace(requestID, 3, 128) || !validPreviewLaunchTrace(correlationID, 3, 128) {
		return errors.New("trace bindings are invalid")
	}
	if class == "inbox_delete" && !validPreviewLaunchTrace(idempotencyKey, 1, 256) {
		return errors.New("idempotency binding is invalid")
	}
	return nil
}

// validTunnelCreate: a tunnel_create credential lets one machine create one tunnel for the person it belongs to, from
// exactly one request body, once.
func validTunnelCreate(accountID, userID, actorID, subject, machineID, operationID, idempotencyKey, requestHash, requestID, correlationID string) bool {
	return validCredentialBindingID(accountID) && userID == accountID && actorID == accountID && subject == accountID && validCredentialBindingID(machineID) &&
		ValidOperationID(operationID) && validPreviewLaunchHash(requestHash) && validPreviewLaunchTrace(idempotencyKey, 1, 256) &&
		validPreviewLaunchTrace(requestID, 3, 128) && validPreviewLaunchTrace(correlationID, 3, 128)
}

func validatePreviewLaunchClaims(claims CredentialClaims) error {
	if claims.AccountID == "" || claims.MachineID == "" || claims.UserID == "" || claims.ActorID == "" || claims.PreviewID == "" || claims.OwnerSessionID == "" || !validPreviewOwnerSessionKind(claims.OwnerSessionKind) || !ValidOperationID(claims.OperationID) {
		return errors.New("identity bindings are incomplete")
	}
	if claims.Subject != claims.UserID || !validCredentialBindingID(claims.AccountID) || !validCredentialBindingID(claims.ActorID) || !validCredentialBindingID(claims.MachineID) || !validCredentialBindingID(claims.PreviewID) || !validCredentialBindingID(claims.OwnerSessionID) {
		return errors.New("identity bindings are invalid")
	}
	if !validPreviewLaunchTrace(claims.IdempotencyKey, 1, 256) || !validPreviewLaunchTrace(claims.RequestID, 3, 128) || !validPreviewLaunchTrace(claims.CorrelationID, 3, 128) {
		return errors.New("trace bindings are invalid")
	}
	if claims.TargetScheme != "http" && claims.TargetScheme != "https" && claims.TargetScheme != "h2c" && claims.TargetScheme != "unix" && claims.TargetScheme != "tcp" {
		return errors.New("target scheme is invalid")
	}
	if claims.TargetAddress == "" || len(claims.TargetAddress) > 512 || strings.ContainsAny(claims.TargetAddress, "\r\n") || (claims.AccessMode != "public" && claims.AccessMode != "private" && claims.AccessMode != "team") {
		return errors.New("target binding is invalid")
	}
	if claims.Endpoint == "" || !strings.HasPrefix(claims.Endpoint, "https://") || strings.ContainsAny(claims.Endpoint, "\r\n") || claims.LeaseDeadline <= claims.IssuedAt || claims.UserDeadline != nil && (*claims.UserDeadline <= claims.IssuedAt || *claims.UserDeadline < claims.LeaseDeadline) {
		return errors.New("lease deadline binding is invalid")
	}
	if claims.CreatedAt <= 0 || claims.LastRenewedAt < claims.CreatedAt || claims.CreatedAt > claims.LeaseDeadline {
		return errors.New("lease timestamps are invalid")
	}
	if claims.ExpectedGeneration < 1 || !validPreviewLaunchETag(claims.LeaseETag, claims.PreviewID, claims.ExpectedGeneration) || !validPreviewLaunchHash(claims.RequestHash) {
		return errors.New("lease generation binding is invalid")
	}
	if !validPreviewLaunchState(claims.State, claims.AllocationState, claims.EdgeState, claims.OriginState) {
		return errors.New("lease state binding is invalid")
	}
	return nil
}

func validatePrivateAccessInput(input CredentialInput) error {
	if !validCredentialBindingID(input.AccountID) || !validCredentialBindingID(input.UserID) || !validCredentialBindingID(input.MachineID) || !validCredentialBindingID(input.SessionID) || !validCredentialBindingID(input.ResourceID) || !validCredentialBindingID(input.RouteID) || !validCredentialBindingID(input.CarrierSessionID) || !validCredentialBindingID(input.EdgeNodeID) || !validPrivateAccessEpoch(input.EdgeProcessEpoch) || input.JTI == "" || input.AccessMode != "private" || input.InstallationGeneration < 1 || input.RouteGeneration < 1 || input.SessionGeneration < 1 || input.ProcessGeneration < 1 || input.ConfigGeneration < 1 || input.AssignmentGeneration < 1 {
		return errors.New("private access identity bindings are incomplete")
	}
	if input.ResourceKind != "preview" && input.ResourceKind != "tunnel" {
		return errors.New("private access resource kind is invalid")
	}
	if input.Protocol != "http" && input.Protocol != "tcp" {
		return errors.New("private access protocol is invalid")
	}
	if input.ResourceKind == "preview" && !ValidOperationID(input.OperationID) {
		return errors.New("private preview operation binding is invalid")
	}
	if input.ResourceKind == "tunnel" && !validCredentialBindingID(input.ConnectorID) {
		return errors.New("private tunnel connector binding is invalid")
	}
	if input.Protocol == "tcp" && input.ResourceKind != "tunnel" {
		return errors.New("private TCP is only supported for tunnels")
	}
	if !validPreviewLaunchHash(input.RequestHash) {
		return errors.New("private access request hash is invalid")
	}
	if !validPreviewLaunchTrace(input.IdempotencyKey, 1, 256) || !validPreviewLaunchTrace(input.RequestID, 3, 128) || !validPreviewLaunchTrace(input.CorrelationID, 3, 128) {
		return errors.New("private access trace is invalid")
	}
	if input.Protocol == "http" {
		if !validPreviewLaunchTrace(input.Method, 1, 32) || !validPreviewLaunchTrace(input.Host, 1, 512) || len(input.Path) < 1 || len(input.Path) > 4096 || !strings.HasPrefix(input.Path, "/") {
			return errors.New("private access HTTP binding is invalid")
		}
	} else if input.Method != "" || input.Host != "" || input.Path != "" {
		return errors.New("private access TCP binding is invalid")
	}
	return nil
}

func validatePrivateAccessClaims(claims CredentialClaims) error {
	if !validCredentialBindingID(claims.AccountID) || !validCredentialBindingID(claims.UserID) || !validCredentialBindingID(claims.MachineID) || !validCredentialBindingID(claims.SessionID) || !validCredentialBindingID(claims.ResourceID) || !validCredentialBindingID(claims.RouteID) || !validCredentialBindingID(claims.CarrierSessionID) || !validCredentialBindingID(claims.EdgeNodeID) || !validPrivateAccessEpoch(claims.EdgeProcessEpoch) || claims.JTI == "" || claims.AccessMode != "private" || claims.InstallationGeneration < 1 || claims.RouteGeneration < 1 || claims.SessionGeneration < 1 || claims.ProcessGeneration < 1 || claims.ConfigGeneration < 1 || claims.AssignmentGeneration < 1 {
		return errors.New("private access identity bindings are incomplete")
	}
	if claims.ResourceKind != "preview" && claims.ResourceKind != "tunnel" {
		return errors.New("private access resource kind is invalid")
	}
	if claims.Protocol != "http" && claims.Protocol != "tcp" {
		return errors.New("private access protocol is invalid")
	}
	if claims.ResourceKind == "preview" && !ValidOperationID(claims.OperationID) {
		return errors.New("private preview operation binding is invalid")
	}
	if claims.ResourceKind == "tunnel" && !validCredentialBindingID(claims.ConnectorID) {
		return errors.New("private tunnel connector binding is invalid")
	}
	if claims.Protocol == "tcp" && claims.ResourceKind != "tunnel" {
		return errors.New("private TCP is only supported for tunnels")
	}
	if !validPreviewLaunchHash(claims.RequestHash) {
		return errors.New("private access request hash is invalid")
	}
	if !validPreviewLaunchTrace(claims.IdempotencyKey, 1, 256) || !validPreviewLaunchTrace(claims.RequestID, 3, 128) || !validPreviewLaunchTrace(claims.CorrelationID, 3, 128) {
		return errors.New("private access trace is invalid")
	}
	if claims.Protocol == "http" {
		if !validPreviewLaunchTrace(claims.Method, 1, 32) || !validPreviewLaunchTrace(claims.Host, 1, 512) || len(claims.Path) < 1 || len(claims.Path) > 4096 || !strings.HasPrefix(claims.Path, "/") {
			return errors.New("private access HTTP binding is invalid")
		}
	} else if claims.Method != "" || claims.Host != "" || claims.Path != "" {
		return errors.New("private access TCP binding is invalid")
	}
	return nil
}

func validateNativePrivateInput(input CredentialInput) error {
	if err := validateMachineServiceFields(input.ResourceKind, input.MachineID, input.ResourceID, input.RouteID, input.Protocol, input.TargetAddress, input.InstallationGeneration, input.BootID, input.PolicyGeneration, input.AnnouncementGeneration); err != nil {
		return err
	}
	if input.CLIClientSessionID == "" || input.AssignmentID == "" {
		return errors.New("native private access session is invalid")
	}
	if input.TokenName != "" && (input.Email != "" || input.Name != "") {
		return errors.New("a token connects without a person")
	}
	return validateNativePrivateValues(input.AccountID, input.MachineID, input.UserID, input.OperationID, input.ResourceKind, input.ResourceID, input.RouteID, input.Protocol, input.TargetScheme, input.TargetAddress, input.ExpectedGeneration, input.RouteGeneration, input.TargetGeneration)
}

func validateNativePrivateClaims(claims CredentialClaims) error {
	if err := validateMachineServiceFields(claims.ResourceKind, claims.MachineID, claims.ResourceID, claims.RouteID, claims.Protocol, claims.TargetAddress, claims.InstallationGeneration, claims.BootID, claims.PolicyGeneration, claims.AnnouncementGeneration); err != nil {
		return err
	}
	if claims.CLIClientSessionID == "" || claims.AssignmentID == "" {
		return errors.New("native private access session is invalid")
	}
	return validateNativePrivateValues(claims.AccountID, claims.MachineID, claims.UserID, claims.OperationID, claims.ResourceKind, claims.ResourceID, claims.RouteID, claims.Protocol, claims.TargetScheme, claims.TargetAddress, claims.ExpectedGeneration, claims.RouteGeneration, claims.TargetGeneration)
}

func validateNativePrivateValues(account, machine, user, operation, resourceKind, resourceID, routeID, protocol, scheme, address string, resourceGeneration, routeGeneration, targetGeneration int64) error {
	validScheme := protocol == "http" && (scheme == "http" || scheme == "https" || scheme == "h2c") || (protocol == "tcp" || protocol == "udp") && scheme == protocol
	if account == "" || machine == "" || user == "" || !ValidOperationID(operation) || !nativeFencedKind(resourceKind) || (protocol != "tcp" && protocol != "udp") || resourceID == "" || routeID == "" || resourceGeneration < 1 || routeGeneration < 1 || targetGeneration < 1 || !validScheme || !ValidNativeTarget(resourceKind, address) {
		return errors.New("native private target is invalid")
	}
	return nil
}

func validPrivateAccessEpoch(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func validCredentialBindingID(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 3 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return false
		}
	}
	return true
}

func validPreviewLaunchTrace(value string, minimum, maximum int) bool {
	if len(value) < minimum || len(value) > maximum {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return false
		}
	}
	return true
}

func validPreviewLaunchHash(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

func validPreviewLaunchETag(value, previewID string, expectedGeneration int64) bool {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return false
	}
	parts := strings.Split(strings.Trim(value, `"`), ":")
	if len(parts) != 4 || parts[0] != "ptv1" || parts[1] != "preview_lease" {
		return false
	}
	decoded, err := base64url.Decode(parts[2])
	if err != nil || string(decoded) != previewID || base64.RawURLEncoding.EncodeToString(decoded) != parts[2] {
		return false
	}
	generation, err := strconv.ParseInt(parts[3], 10, 64)
	return err == nil && generation == expectedGeneration && generation > 0
}

func validPreviewLaunchState(state, allocation, edge, origin string) bool {
	validState := state == "allocating" || state == "connecting" || state == "ready"
	validAllocation := allocation == "pending" || allocation == "ready" || allocation == "failed" || allocation == "released"
	validEdge := edge == "pending" || edge == "ready" || edge == "degraded" || edge == "down"
	validOrigin := origin == "unknown" || origin == "ready" || origin == "unavailable" || origin == "degraded" || origin == "down"
	return validState && validAllocation && validEdge && validOrigin
}

// ValidOperationID bounds opaque operation identifiers shared by descriptor issuers.
func ValidOperationID(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func strictCredentialJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing credential data")
	}
	return nil
}

func (p *Provider) signClaims(proofType string, claims any) (string, error) {
	p.mu.RLock()
	id := p.activeID
	privateKey := append(ed25519.PrivateKey(nil), p.keys[id]...)
	p.mu.RUnlock()
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "typ": proofType, "kid": id})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	unsigned := encode(header) + "." + encode(payload)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(privateKey, []byte(unsigned))), nil
}

// trustDocument is the published JWKS. withdrawn_key_ids is omitted while nothing is withdrawn, so the
// document stays byte-identical to the one strict consumers already parse until a key is withdrawn.
type trustDocument struct {
	Keys            []map[string]string `json:"keys"`
	WithdrawnKeyIDs []string            `json:"withdrawn_key_ids,omitempty"`
}

// JWKSJSON exposes the same public trust document to enrolled infrastructure. withdrawn_key_ids
// lists every key that must no longer be trusted, including ones no longer present in keys; revoked adds
// ids withdrawn elsewhere (an operator's signing-key revocation) to that list.
func (p *Provider) JWKSJSON(revoked ...string) ([]byte, error) {
	p.mu.RLock()
	keys := make([]map[string]string, 0, len(p.keys))
	ids := make([]string, 0, len(p.keys))
	for id := range p.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		privateKey := p.keys[id]
		publicKey := privateKey.Public().(ed25519.PublicKey)
		keys = append(keys, map[string]string{
			"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": id,
			"x": base64.RawURLEncoding.EncodeToString(publicKey),
		})
	}
	ids = ids[:0]
	for id := range p.withdrawn {
		ids = append(ids, id)
	}
	p.mu.RUnlock()
	withdrawn := slices.Compact(slices.Sorted(slices.Values(append(ids, revoked...))))
	if len(withdrawn) > jwks.MaxKeys {
		// Every client refuses a longer withdrawn list and freezes on its last set: fail instead of serving it.
		return nil, fmt.Errorf("trust document would withdraw %d keys, more than the %d clients accept", len(withdrawn), jwks.MaxKeys)
	}
	return json.Marshal(trustDocument{Keys: keys, WithdrawnKeyIDs: withdrawn})
}
func (p *Provider) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	b, err := p.JWKSJSON()
	if err != nil {
		http.Error(w, "trust document unavailable", http.StatusServiceUnavailable)
		return
	}
	p.mu.RLock()
	maxAge := int(p.maxAge.Seconds())
	p.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
	_, _ = w.Write(append(b, '\n'))
}

// ActivePublicKeyPEM returns the active Ed25519 verification key in the
// format required by the Helper relay-config contract.
func (p *Provider) ActivePublicKeyPEM() (string, error) {
	p.mu.RLock()
	key := append(ed25519.PrivateKey(nil), p.keys[p.activeID]...)
	p.mu.RUnlock()
	publicDER, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})), nil
}

func encode(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }

func validateMachineServiceFields(kind, machine, resource, route, protocol, address string, installation int64, boot string, policy, announcement int64) error {
	if !nativeFencedKind(kind) {
		if installation != 0 || boot != "" || policy != 0 || announcement != 0 {
			return errors.New("unexpected machine service fields")
		}
		return nil
	}
	_, port, e := net.SplitHostPort(address)
	if e != nil || resource != machine || protocol != "tcp" && protocol != "udp" || route != protocol+":"+port || installation < 1 || len(boot) < 16 || len(boot) > 64 || strings.ContainsAny(boot, "\x00\r\n") || policy < 1 || announcement < 1 {
		return errors.New("invalid machine service fields")
	}
	return nil
}

func validPreviewOwnerSessionKind(kind string) bool {
	return kind == "local_lease" || kind == "foreground" || kind == "lazy_runtime"
}

// validRecordingReplay: a replay ticket names one recording on one machine for one account of its team, and binds
// either the CLI client session (native) or the browser E2E attachment and key.
func validRecordingReplay(machine, user, account, workspace, kind, resource, cli, attachment, keyDigest string) bool {
	native := cli != "" && attachment == "" && keyDigest == ""
	browser := cli == "" && attachment != "" && validBrowserKeyDigest(keyDigest)
	return machine != "" && user != "" && account == user && workspace != "" && kind == recording.ResourceKind && recording.ValidRecordingID(resource) && (native || browser)
}

// validTerminalDetails accepts a grant for one person to ask one machine about the terminals, or the file lists, its request hash names.
func validTerminalDetails(machine, user, account, assignment, requestHash string) bool {
	return machine != "" && user != "" && account == user && assignment != "" && len(requestHash) == 2*sha256.Size
}

func processCredentialClass(class string) bool {
	switch class {
	case "terminal_operation", "browser_terminal_operation", "exec_operation", "ssh_operation":
		return true
	default:
		return false
	}
}

func validProcessContext(class string, scopes []string, workspaceID, actorAccountID, userID string) bool {
	if workspaceID == "" || len(workspaceID) > 128 || strings.TrimSpace(workspaceID) != workspaceID || strings.ContainsAny(workspaceID, "\x00\r\n") {
		return false
	}
	// Anonymous browser guests may view/control an existing process, but an
	// absent account binding never grants process creation or ENV access.
	if actorAccountID == "" {
		return class == "browser_terminal_operation" && len(scopes) == 1 && (scopes[0] == "terminal:view" || scopes[0] == "terminal:control")
	}
	return actorAccountID == userID
}

// Session-sourced file credentials are send-only and bind an explicit operation and byte policy.
func validFileSource(machine, direction, mode, operation string, maxBytes int64) bool {
	switch direction {
	case "", "send":
	case "receive": // an app's collection: it only downloads what is held for it, from a named source
		return machine != ""
	default:
		return false
	}
	return machine != "" || direction == "send" && ValidOperationID(operation) && validTransferMode(mode, maxBytes)
}

// KeyState is one signing key as an operator sees it: never key material.
type KeyState struct {
	ID        string `json:"key_id"`
	Active    bool   `json:"active"`
	Withdrawn bool   `json:"withdrawn"`
}

// KeyStates lists the keys this mint publishes or withdrew, sorted by id.
func (p *Provider) KeyStates() []KeyState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]KeyState, 0, len(p.keys)+len(p.withdrawn))
	for id := range p.keys {
		out = append(out, KeyState{ID: id, Active: id == p.activeID})
	}
	for id := range p.withdrawn {
		out = append(out, KeyState{ID: id, Withdrawn: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
