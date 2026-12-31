// Package tunnellease owns the control-plane policy for foreground temporary tunnel
// leases. The public resource is deliberately smaller than the persistence
// row: generation is carried by the HTTP ETag and internal state dimensions
// are projected to the canonical tunnel-v1 vocabulary.
package tunnellease

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"

	"github.com/google/uuid"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

const (
	Schema       = tunnelshared.Schema
	Kind         = tunnelshared.Kind
	DefaultLease = 30 * time.Minute
	// DefaultMaxLease is the host runtime's BackgroundLeaseMaximumTTL: a background
	// temporary tunnel without a TTL runs until stopped; the ceiling only bounds the lease row (+1h clock-skew headroom).
	DefaultMaxLease   = 10*365*24*time.Hour + time.Hour
	DefaultOwnerGrace = 30 * time.Second
	// DefaultBackgroundOwnerGrace is how long a background temporary tunnel (host-owned, with a user
	// deadline) survives without an owner heartbeat: the host runtime restarts for updates and
	// resumes its temporary tunnels with the same URL.
	DefaultBackgroundOwnerGrace = 5 * time.Minute
	ReconcileBatchSize          = 100
	maximumCreateTries          = 8
)

var (
	ErrInvalidInput = tunnelstore.ErrInvalidInput
	ErrOwnerDenied  = errors.New("tunnel lease ownership denied")
	// ErrPermanent: somebody made the tunnel lasting, so there is no lease to renew.
	ErrPermanent = errors.New("the tunnel was made permanent")
)

// Repository is the narrow persistence boundary used by this service. All
// mutations remain transactional in tunnelstore, while policy tests
// can use a deterministic fake without PostgreSQL.
type Repository interface {
	ResolveLeaseManagementAccountV1(context.Context, string, string) (string, error)
	VerifyTunnelLeaseOwnerV1(context.Context, string, string, string) (bool, error)
	VerifyTunnelLeaseRenewOwnerV1(context.Context, string, string, string) (bool, error)
	ResolveTunnelLeaseMachineAccountV1(context.Context, string, string, string) (string, error)
	TunnelLeaseStandsV1(ctx context.Context, id string, requireOnline bool) (shared, stands bool, err error)
	TunnelTemporary(context.Context, string) (bool, error)
	TunnelPermanent(ctx context.Context, machineID, id string) (bool, error)
	GetTunnelLeaseV1(context.Context, string, string) (tunnelstore.TunnelLeaseRecord, error)
	CreateTunnelLeaseV1(context.Context, tunnelstore.CreateTunnelLeaseV1Input) (tunnelstore.CreateTunnelLeaseV1Result, error)
	RenewTunnelLeaseV1(context.Context, tunnelstore.RenewTunnelLeaseV1Input) (tunnelstore.RenewTunnelLeaseV1Result, error)
	StopTunnelLeaseV1(context.Context, tunnelstore.StopTunnelLeaseV1Input) (tunnelstore.StopTunnelLeaseV1Result, error)
	ReconcileTunnelLeasesV1(context.Context, tunnelstore.ReconcileTunnelLeasesV1Input) (tunnelstore.ReconcileTunnelLeasesV1Result, error)
}

type Config struct {
	EndpointDomain       string
	LeaseDuration        time.Duration
	MaxLease             time.Duration
	OwnerGrace           time.Duration
	BackgroundOwnerGrace time.Duration
	Tunnels              Tunnels
	Now                  func() time.Time
	NewID                func(prefix string) (string, error)
	Random               io.Reader
}

type Service struct {
	repository           Repository
	endpointDomain       string
	leaseDuration        time.Duration
	maxLease             time.Duration
	ownerGrace           time.Duration
	backgroundOwnerGrace time.Duration
	tunnels              Tunnels
	now                  func() time.Time
	newID                func(prefix string) (string, error)
	random               io.Reader
}

// Tunnels describes tunnels as every other reader sees them (tunnelv1.SQLRepository), by id.
type Tunnels interface {
	Views(ctx context.Context, tunnelIDs []string) (map[string]tunnelv1.TunnelView, error)
}

type Target = tunnelshared.Target

// LazyBinding pins an on-demand tunnel to the policy and installation that allow it.
type LazyBinding struct {
	PolicyID               string
	PolicyGeneration       int64
	InstallationGeneration int64
}

// CreateRequest is the server-facing form of POST /v1/tunnels with a temporary lifetime. RequestHash
// is computed from the original JSON at the HTTP boundary so duplicate-field
// and idempotency semantics are preserved.
type CreateRequest struct {
	// ReservedEndpoint and Lazy are supplied only by authorized lazy activation.
	ReservedEndpoint string
	Lazy             *LazyBinding
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	Target           Target
	ServiceID        string // the published service it opens: Target then says only its scheme and port
	AccessMode       string
	ExpiresAt        *time.Time
	Domains          []string
	IdempotencyKey   string
	RequestHash      [sha256.Size]byte
}

type MutationRequest struct {
	ExpectedGeneration int64
	IdempotencyKey     string
	RequestHash        [sha256.Size]byte
}

// Tunnel is a tunnel with its lease.
type Tunnel = tunnelv1.TunnelView

type LeaseResult struct {
	Tunnel Tunnel
	ETag   string
}

type CreateResult struct {
	Tunnel    Tunnel
	Operation tunnelapi.Operation
	ETag      string
	Replayed  bool
}

type StopResult struct {
	Tunnel   Tunnel
	ETag     string
	Replayed bool
}

func NewService(repository Repository, config Config) (*Service, error) {
	if repository == nil {
		return nil, errors.New("tunnel lease repository is required")
	}
	domain, err := normalizeEndpointDomain(config.EndpointDomain)
	if err != nil {
		return nil, err
	}
	if config.Tunnels == nil {
		return nil, errors.New("tunnel lease views are required")
	}
	now := config.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	leaseDuration := config.LeaseDuration
	if leaseDuration == 0 {
		leaseDuration = DefaultLease
	}
	maxLease := config.MaxLease
	if maxLease == 0 {
		maxLease = DefaultMaxLease
	}
	ownerGrace := config.OwnerGrace
	if ownerGrace == 0 {
		ownerGrace = DefaultOwnerGrace
	}
	backgroundOwnerGrace := config.BackgroundOwnerGrace
	if backgroundOwnerGrace == 0 {
		backgroundOwnerGrace = DefaultBackgroundOwnerGrace
	}
	if backgroundOwnerGrace < ownerGrace {
		backgroundOwnerGrace = ownerGrace
	}
	if leaseDuration <= 0 || maxLease < leaseDuration || ownerGrace <= 0 {
		return nil, errors.New("tunnel lease durations must be positive and max lease must cover the default lease")
	}
	randomSource := config.Random
	if randomSource == nil {
		randomSource = rand.Reader
	}
	idGenerator := config.NewID
	if idGenerator == nil {
		idGenerator = func(prefix string) (string, error) { return randomID(randomSource, prefix) }
	}
	return &Service{
		repository: repository, endpointDomain: domain,
		leaseDuration: leaseDuration, maxLease: maxLease, ownerGrace: ownerGrace, backgroundOwnerGrace: backgroundOwnerGrace,
		tunnels: config.Tunnels,
		now:     now, newID: idGenerator, random: randomSource,
	}, nil
}

func (s *Service) Create(ctx context.Context, request tunnelapi.RequestContext, input CreateRequest) (CreateResult, error) {
	if err := s.authorize(request, "write"); err != nil {
		return CreateResult{}, err
	}
	if (input.OwnerSessionKind == "lazy_runtime") != (input.Lazy != nil) {
		return CreateResult{}, ErrInvalidInput
	}
	if strings.TrimSpace(input.AccessMode) == "" {
		mode, err := s.defaultAccessMode(ctx, request.Actor.Authority(), input.Target.Scheme)
		if err != nil {
			return CreateResult{}, err
		}
		input.AccessMode = mode
	}
	if err := validateCreateRequest(input); err != nil {
		return CreateResult{}, err
	}
	domains, err := tunnelv1.NormalizeLeaseDomains(input.Domains)
	if err != nil {
		return CreateResult{}, err
	}
	input.Domains = domains
	if err := ensureCreateOwner(request.Actor, input.OwnerMachineID, input.OwnerSessionID); err != nil {
		return CreateResult{}, err
	}
	binding := tunnelstore.LazyLeaseAuthority{AccountID: request.Actor.AccountID, MachineID: strings.TrimSpace(input.OwnerMachineID), OwnerSessionID: input.OwnerSessionID, OwnerSessionKind: input.OwnerSessionKind, TargetScheme: input.Target.Scheme, TargetAddress: input.Target.Address, Endpoint: input.ReservedEndpoint, ActivationID: input.IdempotencyKey}
	if input.Lazy != nil {
		binding.PolicyID = input.Lazy.PolicyID
		binding.PolicyGeneration = input.Lazy.PolicyGeneration
		binding.InstallationGeneration = input.Lazy.InstallationGeneration
	}
	signedByOwner := request.Actor.HostID != "" && request.Actor.HostID == binding.MachineID && input.OwnerSessionKind != "lazy_runtime"
	verifyOwner := s.verifyOwner
	if signedByOwner {
		verifyOwner = func(ctx context.Context, actor string, b tunnelstore.LazyLeaseAuthority, mode string) (bool, error) {
			return s.repository.VerifyTunnelLeaseRenewOwnerV1(ctx, actor, b.MachineID, mode)
		}
	}
	shared, err := verifyOwner(ctx, request.Actor.Authority(), binding, normalizedAccessMode(input.AccessMode))
	if err != nil {
		return CreateResult{}, err
	}
	now := s.now().UTC()
	accessMode := normalizedAccessMode(input.AccessMode)
	if accessMode != "public" && accessMode != "private" && accessMode != "team" {
		return CreateResult{}, fmt.Errorf("%w: access_mode must be public, private or team", ErrInvalidInput)
	}
	if !tunnelstore.ValidLeaseTargetV1(input.Target.Scheme, strings.TrimSpace(input.Target.Address), accessMode) || !tunnelstore.ValidLeaseHostHeaderV1(input.Target.Scheme, leaseHostHeader(input.Target)) {
		return CreateResult{}, fmt.Errorf("%w: target is not valid for its scheme and access mode", ErrInvalidInput)
	}
	leaseDeadline, userDeadline, err := s.deadlines(now, input.ExpiresAt)
	if shared && leaseDeadline.After(now.Add(5*time.Minute)) {
		leaseDeadline = now.Add(5 * time.Minute)
	}
	if err != nil {
		return CreateResult{}, err
	}
	var normalizeErr error
	request, normalizeErr = s.normalizeRequest(request)
	if normalizeErr != nil {
		return CreateResult{}, normalizeErr
	}
	requestHash := input.RequestHash
	if requestHash == ([sha256.Size]byte{}) {
		requestHash = hashCreateRequest(input)
	}
	for attempt := 0; attempt < maximumCreateTries; attempt++ {
		leaseID, err := s.newID("tunnel")
		if err != nil {
			return CreateResult{}, fmt.Errorf("allocate tunnel lease ID: %w", err)
		}
		endpoint, err := s.randomEndpoint()
		if input.ReservedEndpoint != "" {
			endpoint = input.ReservedEndpoint
		}
		if err != nil {
			return CreateResult{}, err
		}
		operationID, err := s.newID("operation")
		if err != nil {
			return CreateResult{}, fmt.Errorf("allocate tunnel operation identity: %w", err)
		}
		auditID, err := s.newID("event")
		if err != nil {
			return CreateResult{}, fmt.Errorf("allocate temporary tunnel audit identity: %w", err)
		}
		result, err := s.repository.CreateTunnelLeaseV1(ctx, tunnelstore.CreateTunnelLeaseV1Input{
			OperationID: operationID, LeaseID: leaseID, AuditEventID: auditID,
			AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID, ActorType: actorType(request.Actor),
			OwnerMachineID: strings.TrimSpace(input.OwnerMachineID), OwnerSessionID: strings.TrimSpace(input.OwnerSessionID), OwnerSessionKind: input.OwnerSessionKind,
			TargetScheme: input.Target.Scheme, TargetAddress: strings.TrimSpace(input.Target.Address), ServiceID: input.ServiceID, HostHeader: nullableHostHeader(leaseHostHeader(input.Target)), AccessMode: accessMode,
			Endpoint: endpoint, LeaseDeadline: leaseDeadline, UserDeadline: userDeadline,
			RequestHash: requestHash[:], IdempotencyKey: input.IdempotencyKey, CorrelationID: request.CorrelationID,
			RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: now,
			Domains: input.Domains, OnTeamHost: request.Actor.HostTeamID != "", SignedByOwner: signedByOwner,
		})
		if err == nil {
			view, viewErr := s.view(ctx, result.Lease.ID)
			if viewErr != nil {
				return CreateResult{}, viewErr
			}
			createResult := CreateResult{Tunnel: view, Operation: operationView(result.Operation, request.RequestID),
				ETag: view.ETag, Replayed: result.Replayed}
			return createResult, nil
		}
		if !isEndpointConflict(err) {
			return CreateResult{}, err
		}
	}
	return CreateResult{}, fmt.Errorf("%w: unable to allocate a unique tunnel endpoint", tunnelstore.ErrConflict)
}

// defaultAccessMode is who can open a temporary tunnel whose creator did not choose: the workspace policy's default_access.
// A TCP temporary tunnel is only ever private.
func (s *Service) defaultAccessMode(ctx context.Context, account, scheme string) (string, error) {
	if scheme == "tcp" {
		return policy.AccessPrivate, nil
	}
	reader, ok := s.repository.(interface {
		DefaultLeaseAccessV1(context.Context, string) (string, error)
	})
	if !ok { // unit fakes without a workspace policy
		return policy.AccessPublic, nil
	}
	return reader.DefaultLeaseAccessV1(ctx, account)
}

// Temporary reports whether only a lease keeps this tunnel; false for one that does not exist.
func (s *Service) Temporary(ctx context.Context, tunnelID string) (bool, error) {
	return s.repository.TunnelTemporary(ctx, tunnelID)
}

// Renew keeps a temporary tunnel alive. Only its owner session may, and repeating it is harmless, so it needs neither a
// precondition nor an operation, and it changes nothing but the lease's deadline.
func (s *Service) Renew(ctx context.Context, request tunnelapi.RequestContext, tunnelID, ownerSessionID string) (LeaseResult, error) {
	if err := s.authorize(request, "write"); err != nil {
		return LeaseResult{}, err
	}
	ownerSessionID = strings.TrimSpace(ownerSessionID)
	if ownerSessionID == "" {
		return LeaseResult{}, fmt.Errorf("%w: owner session is required for renewal", ErrInvalidInput)
	}
	request, err := s.machineLeaseRequest(ctx, request, tunnelID)
	if errors.Is(err, ErrOwnerDenied) && request.Actor.HostID != "" {
		if permanent, lookupErr := s.repository.TunnelPermanent(ctx, request.Actor.HostID, tunnelID); lookupErr != nil {
			return LeaseResult{}, lookupErr
		} else if permanent {
			return LeaseResult{}, ErrPermanent
		}
	}
	if err != nil {
		return LeaseResult{}, err
	}
	current, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	if err := ensureRenewCanManage(request, current, ownerSessionID); err != nil {
		return LeaseResult{}, err
	}
	shared, err := s.verifyRenewOwner(ctx, current)
	if err != nil {
		return LeaseResult{}, err
	}
	now := s.now().UTC()
	deadline := now.Add(s.leaseDuration)
	if shared && deadline.After(now.Add(5*time.Minute)) {
		deadline = now.Add(5 * time.Minute)
	}
	if current.UserDeadline.Valid && deadline.After(current.UserDeadline.Time) {
		deadline = current.UserDeadline.Time
	}
	if !deadline.After(now) {
		return LeaseResult{}, tunnelstore.ErrTunnelLeaseDeadlineExceeded
	}
	result, err := s.repository.RenewTunnelLeaseV1(ctx, tunnelstore.RenewTunnelLeaseV1Input{
		AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID, TunnelID: tunnelID,
		OwnerMachineID: current.OwnerMachineID, OwnerSessionID: ownerSessionID, LeaseDeadline: deadline, Now: now,
	})
	if err != nil {
		return LeaseResult{}, s.permanentMeanwhile(ctx, current, err)
	}
	view, err := s.view(ctx, result.Lease.ID)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: view.ETag}, nil
}

// permanentMeanwhile names why a lease that was just read is gone: somebody made its tunnel permanent.
func (s *Service) permanentMeanwhile(ctx context.Context, lease tunnelstore.TunnelLeaseRecord, err error) error {
	if !errors.Is(err, tunnelstore.ErrNotFound) {
		return err
	}
	permanent, lookupErr := s.repository.TunnelPermanent(ctx, lease.OwnerMachineID, lease.ID)
	if lookupErr != nil {
		return errors.Join(err, lookupErr)
	}
	if permanent {
		return ErrPermanent
	}
	return err
}

func (s *Service) Stop(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, mutation MutationRequest) (StopResult, error) {
	if err := s.authorize(request, "write"); err != nil {
		return StopResult{}, err
	}
	if err := validateMutationRequest(mutation); err != nil {
		return StopResult{}, err
	}
	var normalizeErr error
	request, normalizeErr = s.normalizeRequest(request)
	if normalizeErr != nil {
		return StopResult{}, normalizeErr
	}
	managementAccount := request.Actor.AccountID
	if request.Actor.HostID != "" {
		managementAccount = ""
	}
	request, accountErr := s.managementLeaseRequest(ctx, request, tunnelID)
	if accountErr != nil {
		return StopResult{}, accountErr
	}

	current, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return StopResult{}, err
	}
	if managementAccount == "" {
		if err := ensureStopCanManage(request, current); err != nil {
			return StopResult{}, err
		}
	}
	operationID, err := s.newID("operation")
	if err != nil {
		return StopResult{}, err
	}
	auditID, err := s.newID("event")
	if err != nil {
		return StopResult{}, err
	}
	requestHash := mutation.RequestHash
	if requestHash == ([sha256.Size]byte{}) {
		requestHash = hashMutationRequest(tunnelID, mutation.ExpectedGeneration)
	}
	if request.Actor.HostID != "" {
		// Its owner ended: the machine ends the tunnel whatever was changed on it meanwhile.
		mutation.ExpectedGeneration = current.Generation
	}
	result, err := s.repository.StopTunnelLeaseV1(ctx, tunnelstore.StopTunnelLeaseV1Input{
		ManagementAccountID: managementAccount,
		OperationID:         operationID, AuditEventID: auditID, AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID, ActorType: actorType(request.Actor),
		TunnelID: tunnelID, ExpectedGeneration: mutation.ExpectedGeneration, IdempotencyKey: mutation.IdempotencyKey,
		OwnerMachineID: current.OwnerMachineID, OwnerSessionID: current.OwnerSessionID, RequestHash: requestHash[:],
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: s.now().UTC(),
	})
	if err != nil {
		return StopResult{}, s.permanentMeanwhile(ctx, current, err)
	}
	view, err := s.view(ctx, result.Lease.ID)
	if err != nil {
		return StopResult{}, err
	}
	return StopResult{Tunnel: view, ETag: view.ETag, Replayed: result.Replayed}, nil
}

// Reconcile expires leases and releases owners that missed the reconnect
// grace period. The worker supplies a system actor and this method performs no
// user authorization because it is not an HTTP endpoint.
func (s *Service) Reconcile(ctx context.Context, actorID, correlationID, requestID string) (tunnelstore.ReconcileTunnelLeasesV1Result, error) {
	if strings.TrimSpace(actorID) == "" || strings.TrimSpace(correlationID) == "" || strings.TrimSpace(requestID) == "" {
		return tunnelstore.ReconcileTunnelLeasesV1Result{}, fmt.Errorf("%w: reconciliation actor, request ID, and correlation ID are required", ErrInvalidInput)
	}
	return s.repository.ReconcileTunnelLeasesV1(ctx, tunnelstore.ReconcileTunnelLeasesV1Input{
		ActorID: actorID, ActorType: "system", CorrelationID: correlationID, RequestID: requestID,
		Now: s.now().UTC(), OwnerGrace: s.ownerGrace, BackgroundOwnerGrace: s.backgroundOwnerGrace, Limit: ReconcileBatchSize,
	})
}

func (s *Service) view(ctx context.Context, tunnelID string) (Tunnel, error) {
	views, err := s.tunnels.Views(ctx, []string{tunnelID})
	if err != nil {
		return Tunnel{}, err
	}
	view, ok := views[tunnelID]
	if !ok {
		return Tunnel{}, tunnelstore.ErrNotFound
	}
	return view, nil
}

func (s *Service) authorize(request tunnelapi.RequestContext, action string) error {
	return tunnelapi.Authorize(request.Actor, tunnelapi.AccessRequest{
		AccountID: request.Actor.AccountID, Resource: "tunnels", Action: action,
	})
}

func (s *Service) normalizeRequest(request tunnelapi.RequestContext) (tunnelapi.RequestContext, error) {
	if strings.TrimSpace(request.RequestID) == "" {
		if value, err := s.newID("request"); err == nil {
			request.RequestID = value
		} else {
			return tunnelapi.RequestContext{}, fmt.Errorf("allocate tunnel request ID: %w", err)
		}
	}
	if strings.TrimSpace(request.CorrelationID) == "" {
		if value, err := s.newID("correlation"); err == nil {
			request.CorrelationID = value
		} else {
			return tunnelapi.RequestContext{}, fmt.Errorf("allocate temporary tunnel correlation ID: %w", err)
		}
	}
	return request, nil
}

func (s *Service) deadlines(now time.Time, requested *time.Time) (time.Time, sql.NullTime, error) {
	if requested == nil {
		return now.Add(s.leaseDuration), sql.NullTime{}, nil
	}
	deadline := requested.UTC()
	if !deadline.After(now) {
		return time.Time{}, sql.NullTime{}, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidInput)
	}
	if deadline.Sub(now) > s.maxLease {
		return time.Time{}, sql.NullTime{}, fmt.Errorf("%w: expires_at exceeds the maximum temporary tunnel lifetime", ErrInvalidInput)
	}
	return deadline, sql.NullTime{Time: deadline, Valid: true}, nil
}

func (s *Service) randomEndpoint() (string, error) {
	label, err := naming.PublicSlug(s.random)
	if err != nil {
		return "", err
	}
	return "https://" + label + "." + s.endpointDomain, nil
}

func operationView(row dbsqlc.Operation, requestID string) tunnelapi.Operation {
	view := tunnelapi.Operation{
		Schema: Schema, Kind: "operation", ID: row.ID, ResourceKind: row.ResourceKind,
		ResourceID: nullableString(row.ResourceID), Phase: row.Phase, State: row.State,
		Progress: int(row.Progress), Retrying: row.Retrying, CorrelationID: row.CorrelationID,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}
	if row.State == "cancelled" {
		view.State = "canceled"
	}
	if row.State == "uncertain" {
		view.State = "failed"
		if !row.ErrorCode.Valid {
			row.ErrorCode = sql.NullString{String: "operation_outcome_uncertain", Valid: true}
		}
	}
	if row.NextRetryAt.Valid {
		next := row.NextRetryAt.Time.UTC()
		view.NextRetryAt = &next
	}
	if row.ErrorCode.Valid {
		view.Error = &tunnelapi.APIError{
			Schema: Schema, Kind: "error", Code: row.ErrorCode.String, Component: "control",
			Message: "The tunnel operation did not complete.", Outcome: row.Outcome, Retryable: row.Retrying,
			RepairAction: "inspect_operation", RequestID: requestID, CorrelationID: row.CorrelationID,
		}
	}
	return view
}

func validateCreateRequest(input CreateRequest) error {
	if strings.TrimSpace(input.OwnerMachineID) == "" || strings.TrimSpace(input.OwnerSessionID) == "" || !tunnelstore.ValidLeaseOwnerSessionKind(input.OwnerSessionKind) {
		return fmt.Errorf("%w: owner machine and session are required", ErrInvalidInput)
	}
	if strings.TrimSpace(input.IdempotencyKey) == "" || len(input.IdempotencyKey) > 256 {
		return fmt.Errorf("%w: idempotency key is required", ErrInvalidInput)
	}
	if ip, err := netip.ParseAddr(connectorprotocol.OriginHost(strings.TrimSpace(input.Target.Address))); err == nil && lanaddr.PB(ip) {
		return tunnelv1.ErrTargetPB
	}
	if !tunnelstore.ValidLeaseTargetV1(input.Target.Scheme, strings.TrimSpace(input.Target.Address), normalizedAccessMode(input.AccessMode)) || !tunnelstore.ValidLeaseHostHeaderV1(input.Target.Scheme, leaseHostHeader(input.Target)) {
		return fmt.Errorf("%w: target is not valid for its scheme and access mode", ErrInvalidInput)
	}
	return nil
}

func normalizedAccessMode(raw string) string {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return "public"
	}
	return mode
}

func validateMutationRequest(input MutationRequest) error {
	if input.ExpectedGeneration < 1 {
		return fmt.Errorf("%w: If-Match generation is required", ErrInvalidInput)
	}
	if strings.TrimSpace(input.IdempotencyKey) == "" || len(input.IdempotencyKey) > 256 {
		return fmt.Errorf("%w: idempotency key is required", ErrInvalidInput)
	}
	return nil
}

func ensureRenewCanManage(request tunnelapi.RequestContext, row tunnelstore.TunnelLeaseRecord, ownerSessionID string) error {
	actor := request.Actor
	if actor.Role == "admin" || actor.Role == "system_worker" {
		return nil
	}
	if strings.TrimSpace(actor.MachineID) == "" && strings.TrimSpace(actor.HostID) == "" {
		return ErrOwnerDenied
	}
	if actor.MachineID != "" && actor.MachineID != row.OwnerMachineID {
		return ErrOwnerDenied
	}
	if actor.HostID != "" && actor.HostID != row.OwnerMachineID {
		return ErrOwnerDenied
	}
	if strings.TrimSpace(ownerSessionID) == "" || ownerSessionID != row.OwnerSessionID {
		return ErrOwnerDenied
	}
	return nil
}

func ensureStopCanManage(request tunnelapi.RequestContext, row tunnelstore.TunnelLeaseRecord) error {
	actor := request.Actor
	if actor.Role == "admin" || actor.Role == "system_worker" {
		return nil
	}
	if actor.MachineID != "" && actor.MachineID != row.OwnerMachineID {
		return ErrOwnerDenied
	}
	if actor.HostID != "" && actor.HostID != row.OwnerMachineID {
		return ErrOwnerDenied
	}
	return nil
}

func ensureCreateOwner(actor tunnelapi.Actor, ownerMachineID, ownerSessionID string) error {
	ownerMachineID = strings.TrimSpace(ownerMachineID)
	ownerSessionID = strings.TrimSpace(ownerSessionID)
	if ownerMachineID == "" || ownerSessionID == "" {
		return ErrOwnerDenied
	}
	if actor.MachineID != "" || actor.HostID != "" {
		if actor.MachineID != "" && actor.MachineID != ownerMachineID {
			return ErrOwnerDenied
		}
		if actor.HostID != "" && actor.HostID != ownerMachineID {
			return ErrOwnerDenied
		}
	}
	return nil
}

func actorType(actor tunnelapi.Actor) string {
	if actor.HostTeamID != "" && actor.ActorID != actor.HostID { // a person asked the team's machine for it
		return "user"
	}
	if actor.HostID != "" {
		return "host"
	}
	if actor.Role == "system_worker" {
		return "system"
	}
	if actor.Role == "edge" {
		return "edge"
	}
	return "user"
}

func normalizeEndpointDomain(raw string) (string, error) {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if domain == "" || strings.ContainsAny(domain, "/:@?#") || strings.Contains(domain, "://") {
		return "", fmt.Errorf("%w: endpoint domain must be a host name", ErrInvalidInput)
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: endpoint domain must contain at least two labels", ErrInvalidInput)
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%w: endpoint domain label is invalid", ErrInvalidInput)
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return "", fmt.Errorf("%w: endpoint domain label is invalid", ErrInvalidInput)
			}
		}
	}
	return domain, nil
}

func hashCreateRequest(input CreateRequest) [sha256.Size]byte {
	payload := struct {
		OwnerMachineID   string     `json:"owner_machine_id"`
		OwnerSessionID   string     `json:"owner_session_id"`
		OwnerSessionKind string     `json:"owner_session_kind"`
		Target           Target     `json:"target"`
		ServiceID        string     `json:"service_id,omitempty"`
		AccessMode       string     `json:"access_mode,omitempty"`
		ExpiresAt        *time.Time `json:"expires_at"`
		Domains          []string   `json:"domains"`
	}{input.OwnerMachineID, input.OwnerSessionID, input.OwnerSessionKind, input.Target, input.ServiceID, input.AccessMode, input.ExpiresAt, input.Domains}
	encoded, _ := json.Marshal(payload)
	return sha256.Sum256(encoded)
}

func hashMutationRequest(tunnelID string, generation int64) [sha256.Size]byte {
	payload := struct {
		TunnelID   string `json:"tunnel_id"`
		Generation int64  `json:"generation"`
	}{tunnelID, generation}
	encoded, _ := json.Marshal(payload)
	return sha256.Sum256(encoded)
}

func isEndpointConflict(err error) bool {
	return unaryLeaseCause(err, tunnelstore.ErrEndpointConflict)
}

func nullableString(value sql.NullString) string {
	if value.Valid {
		return value.String
	}
	return ""
}

func randomID(source io.Reader, prefix string) (string, error) {
	value, err := uuid.NewRandomFromReader(source)
	if err != nil {
		return "", err
	}
	return prefix + "_" + value.String(), nil
}

// Management resolves the persisted owner from the authenticated actor's current
// machine grant. Machine proofs instead identify the exact target for cleanup.
func (s *Service) managementLeaseRequest(ctx context.Context, request tunnelapi.RequestContext, leased string) (tunnelapi.RequestContext, error) {
	if request.Actor.HostID != "" {
		return s.machineLeaseRequest(ctx, request, leased)
	}
	account, err := s.repository.ResolveLeaseManagementAccountV1(ctx, request.Actor.AccountID, leased)
	if err != nil {
		return request, err
	}
	request.Actor.AccountID = account
	return request, nil
}

// Machine proofs retain the enrollment issuer while the lease retains its
// creator's account. Resource ownership is never taken from request JSON.
func (s *Service) machineLeaseRequest(ctx context.Context, request tunnelapi.RequestContext, leased string) (tunnelapi.RequestContext, error) {
	machine := request.Actor.MachineID
	if request.Actor.HostID != "" {
		if machine != "" && machine != request.Actor.HostID {
			return request, ErrOwnerDenied
		}
		machine = request.Actor.HostID
	}
	if machine == "" {
		return request, nil
	}
	account, err := s.repository.ResolveTunnelLeaseMachineAccountV1(ctx, request.Actor.AccountID, machine, leased)
	if unaryLeaseCause(err, tunnelstore.ErrOwnerNotFound) {
		return request, &leaseOwnerDenial{cause: err}
	}
	if err != nil {
		return request, err
	}
	request.Actor.AccountID = account
	return request, nil
}

func lazyLeaseRecordAuthority(current tunnelstore.TunnelLeaseRecord) tunnelstore.LazyLeaseAuthority {
	return tunnelstore.LazyLeaseAuthority{AccountID: current.AccountID, MachineID: current.OwnerMachineID, OwnerSessionID: current.OwnerSessionID, OwnerSessionKind: current.OwnerSessionKind, TargetScheme: current.TargetScheme, TargetAddress: current.TargetAddress, Endpoint: current.Endpoint, TunnelID: current.ID}
}

// verifyRenewOwner lets a foreground lease (kept while its machine sleeps) renew before the machine's
// first heartbeat after a wake marks it online; the session id and generation still authorize the renew.
// A team's tunnel goes on when its maker's SSO sign-in in the team runs out: only a person who acts is asked for it. One on
// a machine the team owns goes on whoever made it.
func (s *Service) verifyRenewOwner(ctx context.Context, current tunnelstore.TunnelLeaseRecord) (bool, error) {
	foreground := current.OwnerSessionKind == "foreground" || (current.OwnerSessionKind == "local_lease" && !current.UserDeadline.Valid)
	// The machine renews all its tunnels in one request, which names no workspace: each is asked for in its own.
	if team := current.OwnerTeamID.String; team != "" {
		ctx = workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	}
	verify := func() (bool, error) {
		return s.verifyOwner(ctx, current.AccountID, lazyLeaseRecordAuthority(current), current.AccessMode)
	}
	if foreground {
		verify = func() (bool, error) {
			return s.repository.VerifyTunnelLeaseRenewOwnerV1(ctx, current.AccountID, current.OwnerMachineID, current.AccessMode)
		}
	}
	shared, err := verify()
	// A lazy runtime's authority asks no sign-in, so its refusal is never about one.
	if !errors.Is(err, tunnelstore.ErrOwnerNotFound) && !errors.Is(err, tunnelstore.ErrLeasePublicationDenied) || current.OwnerSessionKind == "lazy_runtime" {
		return shared, err
	}
	shared, stands, standsErr := s.repository.TunnelLeaseStandsV1(ctx, current.ID, !foreground)
	if standsErr != nil {
		return false, standsErr
	}
	if stands {
		return shared, nil
	}
	return false, err
}

// verifyOwner: whether actor (an account, or a team's machine for its team) may have this temporary tunnel on the machine.
func (s *Service) verifyOwner(ctx context.Context, actor string, b tunnelstore.LazyLeaseAuthority, mode string) (bool, error) {
	if b.OwnerSessionKind != "lazy_runtime" {
		return s.repository.VerifyTunnelLeaseOwnerV1(ctx, actor, b.MachineID, mode)
	}
	if mode == "public" {
		return false, tunnelstore.ErrLeasePublicationDenied
	}
	verifier, ok := s.repository.(interface {
		VerifyLazyTunnelLeaseV1(context.Context, tunnelstore.LazyLeaseAuthority) (bool, error)
	})
	if !ok {
		return false, ErrOwnerDenied
	}
	return verifier.VerifyLazyTunnelLeaseV1(ctx, b)
}

// unaryLeaseCause permits owned sentinel decisions only through a complete
// single cause chain. Independent joined failures and unresolved chains cannot
// authorize a retry or be downgraded to a user denial.
func unaryLeaseCause(err, target error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	for depth := 0; err != nil && depth < 32; depth++ {
		if err == target {
			return true
		}
		if _, joined := err.(interface{ Unwrap() []error }); joined {
			return false
		}
		wrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapper.Unwrap()
	}
	return false
}

type leaseOwnerDenial struct{ cause error }

func (*leaseOwnerDenial) Error() string        { return "tunnel lease ownership denied" }
func (e *leaseOwnerDenial) Unwrap() error      { return e.cause }
func (*leaseOwnerDenial) Is(target error) bool { return target == ErrOwnerDenied }

// leaseHostHeader is the target's Host header in its stored form: trimmed and lower case.
func leaseHostHeader(target Target) string {
	return strings.ToLower(strings.TrimSpace(target.HostHeader))
}

func nullableHostHeader(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}
