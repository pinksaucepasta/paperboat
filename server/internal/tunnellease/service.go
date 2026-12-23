// Package tunnellease owns the control-plane policy for foreground temporary tunnel
// leases. The public resource is deliberately smaller than the persistence
// row: generation is carried by the HTTP ETag and internal state dimensions
// are projected to the canonical tunnel-v1 vocabulary.
package tunnellease

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"

	"github.com/google/uuid"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/leasedispatch"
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
	maxLeaseCursorPayload       = 1024
	maxLeaseCursorEncoded       = 2048
	maximumCreateTries          = 8
	cursorKind                  = "temporary_tunnel" // its cursors are not the lasting tunnels'
)

var (
	ErrInvalidInput       = tunnelstore.ErrInvalidInput
	ErrOwnerDenied        = errors.New("tunnel lease ownership denied")
	ErrAccessOwnerOnly    = tunnelstore.ErrLeaseAccessOwnerOnly
	ErrAttachmentNotReady = errors.New("tunnel carrier attachment is not ready")
)

// AttachmentReadiness is the server-authoritative gate between the carrier
// attachment lifecycle and the public tunnel lease. Implementations must
// require the exact operation, temporary tunnel, owner machine, and foreground session
// to have both authenticated edge and origin readiness.
type AttachmentReadiness interface {
	RequireLeaseAttachmentReady(context.Context, string, string, string, string, string) error
}

// Repository is the narrow persistence boundary used by this service. All
// mutations remain transactional in tunnelstore, while policy tests
// can use a deterministic fake without PostgreSQL.
type Repository interface {
	ResolveLeaseManagementAccountV1(context.Context, string, string) (string, error)
	VerifyTunnelLeaseOwnerV1(context.Context, string, string, string) (bool, error)
	VerifyTunnelLeaseRenewOwnerV1(context.Context, string, string, string) (bool, error)
	ResolveTunnelLeaseMachineAccountV1(context.Context, string, string, string) (string, error)
	TunnelTemporary(context.Context, string) (bool, error)
	GetTunnelLeaseV1(context.Context, string, string) (tunnelstore.TunnelLeaseRecord, error)
	GetTunnelLeaseCreateOperationV1(context.Context, string, string) (dbsqlc.Operation, error)
	ListTunnelLeasesV1(context.Context, tunnelstore.ListTunnelLeasesV1Input) ([]tunnelstore.TunnelLeaseRecord, error)
	CountTunnelLeasesV1(context.Context, string) (int, error)
	CreateTunnelLeaseV1(context.Context, tunnelstore.CreateTunnelLeaseV1Input) (tunnelstore.CreateTunnelLeaseV1Result, error)
	RenewTunnelLeaseV1(context.Context, tunnelstore.RenewTunnelLeaseV1Input) (tunnelstore.RenewTunnelLeaseV1Result, error)
	StopTunnelLeaseV1(context.Context, tunnelstore.StopTunnelLeaseV1Input) (tunnelstore.StopTunnelLeaseV1Result, error)
	SetLeaseAccessV1(context.Context, tunnelstore.SetLeaseAccessV1Input) (tunnelstore.TunnelLeaseRecord, error)
	MarkTunnelLeaseReadyV1(context.Context, tunnelstore.MarkTunnelLeaseReadyV1Input) (tunnelstore.TunnelLeaseRecord, error)
	ReconcileTunnelLeasesV1(context.Context, tunnelstore.ReconcileTunnelLeasesV1Input) (tunnelstore.ReconcileTunnelLeasesV1Result, error)
}

type Config struct {
	EndpointDomain       string
	CursorKey            []byte
	LeaseDuration        time.Duration
	MaxLease             time.Duration
	OwnerGrace           time.Duration
	BackgroundOwnerGrace time.Duration
	Dispatcher           Dispatcher
	AttachmentReadiness  AttachmentReadiness
	Domains              DomainReader
	Now                  func() time.Time
	NewID                func(prefix string) (string, error)
	Random               io.Reader
}

type Service struct {
	repository           Repository
	endpointDomain       string
	cursors              *cursorCodec
	leaseDuration        time.Duration
	maxLease             time.Duration
	ownerGrace           time.Duration
	backgroundOwnerGrace time.Duration
	dispatcher           Dispatcher
	attachmentReadiness  AttachmentReadiness
	domains              DomainReader
	now                  func() time.Time
	newID                func(prefix string) (string, error)
	random               io.Reader
}

// DomainReader describes the custom hostnames of temporary tunnels, by tunnel id (tunnelv1.SQLRepository).
type DomainReader interface {
	LeaseDomains(context.Context, []string) (map[string][]tunnelv1.DomainView, error)
}

type Target = leasedispatch.Target

// CreateRequest is the server-facing form of POST /v1/temporary tunnels. RequestHash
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

const (
	EndpointReady                = "ready"
	EndpointCustomDomainNotReady = "custom_domain_not_ready"
	// EndpointEnded is a lease that ended (stopped, expired or its owner disconnected): it has no endpoint.
	EndpointEnded = "ended"
)

// Temporary tunnel is a temporary tunnel; its JSON is the tunnel with its lease.
type Tunnel = tunnelshared.Leased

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

type LeasePage struct {
	Items      []Tunnel `json:"items"`
	NextCursor string   `json:"next_cursor,omitempty"`
	Total      int      `json:"total"` // every temporary tunnel the cursor pages through with these filters
}

type ReconcileResult struct {
	Expired   []Tunnel
	OwnerLost []Tunnel
	HasMore   bool
}

func NewService(repository Repository, config Config) (*Service, error) {
	if repository == nil {
		return nil, errors.New("tunnel lease repository is required")
	}
	domain, err := normalizeEndpointDomain(config.EndpointDomain)
	if err != nil {
		return nil, err
	}
	cursors, err := newCursorCodec(config.CursorKey)
	if err != nil {
		return nil, err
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
		repository: repository, endpointDomain: domain, cursors: cursors,
		leaseDuration: leaseDuration, maxLease: maxLease, ownerGrace: ownerGrace, backgroundOwnerGrace: backgroundOwnerGrace,
		dispatcher: config.Dispatcher, attachmentReadiness: config.AttachmentReadiness, domains: config.Domains,
		now: now, newID: idGenerator, random: randomSource,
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
		mode, err := s.defaultAccessMode(ctx, request.Actor.AccountID, input.Target.Scheme)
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
	shared, err := s.verifyOwner(ctx, binding, normalizedAccessMode(input.AccessMode))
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
			TargetScheme: input.Target.Scheme, TargetAddress: strings.TrimSpace(input.Target.Address), HostHeader: nullableHostHeader(leaseHostHeader(input.Target)), AccessMode: accessMode,
			Endpoint: endpoint, LeaseDeadline: leaseDeadline, UserDeadline: userDeadline,
			RequestHash: requestHash[:], IdempotencyKey: input.IdempotencyKey, CorrelationID: request.CorrelationID,
			RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: now,
			Domains: input.Domains,
		})
		if err == nil {
			view, viewErr := s.leaseView(ctx, result.Lease)
			if viewErr != nil {
				return CreateResult{}, viewErr
			}
			createResult := CreateResult{Tunnel: view, Operation: operationView(result.Operation, request.RequestID),
				ETag: tunnelapi.ETag(Kind, result.Lease.ID, result.Lease.Generation), Replayed: result.Replayed}
			if s.dispatcher != nil && createOperationNeedsDispatch(createResult.Operation, result.Replayed) {
				if dispatchErr := s.dispatchCreatedLease(ctx, request, input.IdempotencyKey, createResult, input.Lazy, result.Lease.Endpoint); dispatchErr != nil {
					return CreateResult{}, dispatchErr
				}
			}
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

// ConfigureDispatcher installs the post-commit host dispatcher. Keeping this
// separate from NewService lets app composition construct the signer and
// route resolver after the persistence service without changing policy tests.
func (s *Service) ConfigureDispatcher(dispatcher Dispatcher) {
	if s != nil {
		s.dispatcher = dispatcher
	}
}

func createOperationNeedsDispatch(operation tunnelapi.Operation, replayed bool) bool {
	switch operation.State {
	case "pending", "running", "uncertain":
		return true
	}
	// operationView intentionally exposes durable uncertainty as a failed
	// operation to clients, while retaining a typed retry signal. An exact
	// idempotent create replay must retry the same dispatch rather than leave
	// the lease pending forever after an uncertain network outcome.
	return replayed && operation.Error != nil && operation.Error.Retryable &&
		(operation.Error.Code == "operation_outcome_uncertain" || operation.Error.Code == "tunnel_dispatch_uncertain" || operation.Error.Outcome == "uncertain")
}

func (s *Service) dispatchCreatedLease(ctx context.Context, request tunnelapi.RequestContext, idempotencyKey string, created CreateResult, lazy *LazyBinding, identityEndpoint string) error {
	dispatch := DispatchRequest{Request: leasedispatch.Request{
		Lazy:   lazy,
		Schema: Schema, Kind: LeaseDispatchKind, TunnelID: created.Tunnel.ID, OperationID: created.Operation.ID,
		AccountID: created.Tunnel.AccountID, ActorID: created.Tunnel.ActorID, OwnerMachineID: created.Tunnel.OwnerMachineID,
		OwnerSessionID: created.Tunnel.OwnerSessionID, OwnerSessionKind: created.Tunnel.OwnerSessionKind, Target: created.Tunnel.Target, AccessMode: created.Tunnel.AccessMode,
		Endpoint: identityEndpoint, LeaseDeadline: created.Tunnel.LeaseDeadline, UserDeadline: created.Tunnel.UserDeadline,
		LeaseETag: created.ETag, State: created.Tunnel.State, AllocationState: created.Tunnel.AllocationState,
		EdgeState: created.Tunnel.EdgeState, OriginState: created.Tunnel.OriginState, CreatedAt: created.Tunnel.CreatedAt,
		LastRenewedAt: created.Tunnel.LastRenewedAt, ExpectedGeneration: generationFromETag(created.ETag),
		IdempotencyKey: idempotencyKey, RequestID: request.RequestID, CorrelationID: request.CorrelationID,
	}}
	hash, err := dispatch.ComputeRequestHash()
	if err != nil {
		return s.recordDispatchFailure(ctx, request, created, err, false)
	}
	dispatch.RequestHash = hash
	outcome, err := s.dispatcher.Dispatch(ctx, dispatch)
	if err != nil {
		return s.recordDispatchFailure(ctx, request, created, err, dispatchErrorUncertain(err))
	}
	if outcome.Schema != Schema || outcome.Kind != LeaseDispatchKind || outcome.TunnelID != dispatch.TunnelID || outcome.OperationID != dispatch.OperationID || (outcome.State != "accepted" && outcome.State != "ready" && outcome.State != "failed") || outcome.Generation < dispatch.ExpectedGeneration {
		return s.recordDispatchFailure(ctx, request, created, fmt.Errorf("%w: response binding mismatch", ErrDispatchMismatch), false)
	}
	if outcome.State == "failed" {
		return s.recordDispatchFailure(ctx, request, created, ErrDispatchFailed, false)
	}
	// accepted and ready are both transport acknowledgements. The host must
	// call the machine-auth readiness endpoint after the actual edge/origin
	// checks; only that CAS can complete the create operation.
	return nil
}

var (
	ErrDispatchFailed = errors.New("tunnel dispatch was rejected by the machine")
)

// A transport-owned outcome applies to its own unary cause chain. Joined
// siblings must each prove a known outcome; unresolved chains are uncertain so
// retries retain the committed operation identity instead of creating a second.
func dispatchErrorUncertain(err error) (uncertain bool) {
	uncertain = true
	defer func() {
		if recover() != nil {
			uncertain = true
		}
	}()
	remaining := 32
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil || remaining == 0 {
			return true
		}
		remaining--
		value := reflect.ValueOf(current)
		if value.Kind() == reflect.Pointer && value.IsNil() {
			return true
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 || len(children) > remaining {
				return true
			}
			for _, child := range children {
				if visit(child) {
					return true
				}
			}
			return false
		}
		if classified, ok := current.(interface{ UncertainOutcome() bool }); ok {
			return classified.UncertainOutcome()
		}
		if current == ErrDispatchFailed || current == ErrDispatchRejected || current == ErrDispatchInvalid || current == ErrDispatchMismatch {
			return false
		}
		if wrapper, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapper.Unwrap())
		}
		return true
	}
	return visit(err)
}

func generationFromETag(etag string) int64 {
	parts := strings.Split(strings.Trim(etag, `"`), ":")
	if len(parts) != 4 {
		return 0
	}
	generation, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return 0
	}
	return generation
}

// dispatchRecordTimeout bounds storing a dispatch outcome. It is independent of the request: after a dispatch
// timeout or a client hang-up the request context is already done.
const dispatchRecordTimeout = 2 * time.Second

// DispatchRecordError is an uncertain dispatch whose outcome could also not be stored. Dispatch stays the
// failure the caller is told about; both causes remain traversable.
type DispatchRecordError struct{ Dispatch, Record error }

func (e *DispatchRecordError) Error() string   { return errors.Join(e.Dispatch, e.Record).Error() }
func (e *DispatchRecordError) Unwrap() []error { return []error{e.Dispatch, e.Record} }

type dispatchUncertainRecorder interface {
	MarkTunnelLeaseDispatchUncertainV1(context.Context, tunnelstore.MarkTunnelLeaseDispatchUncertainV1Input) error
}

func (s *Service) recordDispatchFailure(ctx context.Context, request tunnelapi.RequestContext, created CreateResult, dispatchErr error, uncertain bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchRecordTimeout)
	defer cancel()
	if uncertain {
		if recorder, ok := s.repository.(dispatchUncertainRecorder); ok {
			auditID, idErr := s.newID("event")
			if idErr != nil {
				return errors.Join(dispatchErr, idErr)
			}
			if markErr := recorder.MarkTunnelLeaseDispatchUncertainV1(ctx, tunnelstore.MarkTunnelLeaseDispatchUncertainV1Input{
				AuditEventID: auditID, AccountID: created.Tunnel.AccountID, ActorID: created.Tunnel.ActorID, ActorType: actorType(request.Actor),
				TunnelID: created.Tunnel.ID, ErrorCode: "tunnel_dispatch_uncertain", CorrelationID: request.CorrelationID,
				RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: s.now().UTC(),
			}); markErr != nil {
				return &DispatchRecordError{Dispatch: dispatchErr, Record: markErr}
			}
		}
		// A repository that predates the optional uncertain-operation method
		// still receives the typed transport error. No ready state is reported.
		return dispatchErr
	}
	// Mark a known rejection as failed through the existing readiness CAS. It
	// advances the same generation and fails the original create operation in
	// one transaction, without fabricating readiness.
	auditID, err := s.newID("event")
	if err != nil {
		return errors.Join(dispatchErr, err)
	}
	_, markErr := s.repository.MarkTunnelLeaseReadyV1(ctx, tunnelstore.MarkTunnelLeaseReadyV1Input{
		AuditEventID: auditID, AccountID: created.Tunnel.AccountID, ActorID: created.Tunnel.ActorID, ActorType: actorType(request.Actor),
		// "unavailable" is the public temporary tunnel projection. Persistence stores
		// the internal origin state "down" and leaseView maps it back to
		// "unavailable" for clients.
		TunnelID: created.Tunnel.ID, ExpectedGeneration: generationFromETag(created.ETag), AllocationState: "failed", EdgeState: "down", OriginState: "down",
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: s.now().UTC(),
	})
	if markErr != nil {
		return errors.Join(dispatchErr, markErr)
	}
	return dispatchErr
}

func (s *Service) Get(ctx context.Context, request tunnelapi.RequestContext, tunnelID string) (LeaseResult, error) {
	if err := s.authorize(request, "read"); err != nil {
		return LeaseResult{}, err
	}
	if strings.TrimSpace(tunnelID) == "" {
		return LeaseResult{}, fmt.Errorf("%w: temporary tunnel ID is required", ErrInvalidInput)
	}
	viewer := request.Actor.AccountID
	request, accountErr := s.managementLeaseRequest(ctx, request, tunnelID)
	if accountErr != nil {
		return LeaseResult{}, accountErr
	}

	lease, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	view, err := s.leaseView(ctx, lease)
	if err != nil {
		return LeaseResult{}, err
	}
	if reader, ok := s.repository.(interface {
		AttachedTeams(context.Context, string, string) ([]string, error)
	}); ok && lease.AccountID == viewer {
		if view.AttachedTeamIDs, err = reader.AttachedTeams(ctx, viewer, tunnelID); err != nil {
			return LeaseResult{}, err
		}
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, lease.ID, lease.Generation)}, nil
}

// Temporary reports whether only a lease keeps this tunnel; false for one that does not exist.
func (s *Service) Temporary(ctx context.Context, tunnelID string) (bool, error) {
	return s.repository.TunnelTemporary(ctx, tunnelID)
}

func (s *Service) List(ctx context.Context, request tunnelapi.RequestContext, rawCursor string, limit int) (LeasePage, error) {
	if _, selected := workspace.FromContext(ctx); !selected {
		ctx = workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	}
	if err := s.authorize(request, "read"); err != nil {
		return LeasePage{}, err
	}
	if limit < 1 || limit > tunnelapi.MaximumPageLimit {
		return LeasePage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidInput, tunnelapi.MaximumPageLimit)
	}
	var after *leaseCursor
	if strings.TrimSpace(rawCursor) != "" {
		position, err := s.cursors.Decode(rawCursor, workspaceCursorPrincipal(ctx, request.Actor.AccountID))
		if err != nil {
			return LeasePage{}, err
		}
		after = &position
	}
	var afterCreatedAt sql.NullTime
	var afterID sql.NullString
	if after != nil {
		afterCreatedAt = sql.NullTime{Time: after.CreatedAt, Valid: true}
		afterID = sql.NullString{String: after.ID, Valid: true}
	}
	rows, err := s.repository.ListTunnelLeasesV1(ctx, tunnelstore.ListTunnelLeasesV1Input{
		AccountID: request.Actor.AccountID, AfterCreatedAt: afterCreatedAt, AfterID: afterID, Limit: int32(limit + 1),
	})
	if err != nil {
		return LeasePage{}, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	// A first page that is not full holds every temporary tunnel, so its length is the total: no second pass over the policy function.
	total := len(rows)
	if hasMore || after != nil {
		if total, err = s.repository.CountTunnelLeasesV1(ctx, request.Actor.AccountID); err != nil {
			return LeasePage{}, err
		}
	}
	items, err := s.leaseViews(ctx, rows)
	if err != nil {
		return LeasePage{}, err
	}
	page := LeasePage{Items: items, Total: total}
	if hasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		page.NextCursor, err = s.cursors.Encode(leaseCursor{AccountID: workspaceCursorPrincipal(ctx, request.Actor.AccountID), CreatedAt: last.CreatedAt.UTC(), ID: last.ID})
		if err != nil {
			return LeasePage{}, err
		}
	}
	return page, nil
}

// CursorAfter is the List cursor of what comes after (createdAt, id) under ctx's workspace and filters. The position
// need not be a temporary tunnel: the list of tunnels passes a tunnel's (httpapi publicationList).
func (s *Service) CursorAfter(ctx context.Context, request tunnelapi.RequestContext, createdAt time.Time, id string) (string, error) {
	return s.cursors.Encode(leaseCursor{AccountID: workspaceCursorPrincipal(ctx, request.Actor.AccountID), CreatedAt: createdAt.UTC(), ID: id})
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
		return LeaseResult{}, err
	}
	view, err := s.leaseView(ctx, result.Lease)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, result.Lease.ID, result.Lease.Generation)}, nil
}

// SetAccess changes who can open a running temporary tunnel. Only a person may ask, never the owner machine's own proof. Someone
// who manages another person's temporary tunnel can close it to its owner, not open it to more people; public needs a machine
// that may publish, the same check every later renewal repeats.
func (s *Service) SetAccess(ctx context.Context, request tunnelapi.RequestContext, tunnelID, accessMode string) (LeaseResult, error) {
	if err := s.authorize(request, "write"); err != nil {
		return LeaseResult{}, err
	}
	if request.Actor.HostID != "" {
		return LeaseResult{}, ErrOwnerDenied
	}
	if accessMode != "public" && accessMode != "private" && accessMode != "team" {
		return LeaseResult{}, fmt.Errorf("%w: access_mode must be public, private or team", ErrInvalidInput)
	}
	request, err := s.normalizeRequest(request)
	if err != nil {
		return LeaseResult{}, err
	}
	asker := request.Actor.AccountID
	request, err = s.managementLeaseRequest(ctx, request, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	current, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	if current.OwnerSessionKind == "lazy_runtime" {
		return LeaseResult{}, fmt.Errorf("%w: an on-demand temporary tunnel takes its access from its policy", ErrInvalidInput)
	}
	if !tunnelstore.ValidLeaseTargetV1(current.TargetScheme, current.TargetAddress, accessMode) {
		return LeaseResult{}, fmt.Errorf("%w: target is not valid for its scheme and access mode", ErrInvalidInput)
	}
	if accessMode != current.AccessMode && accessMode != "private" {
		if asker != current.AccountID {
			return LeaseResult{}, ErrAccessOwnerOnly
		}
		if _, err := s.repository.VerifyTunnelLeaseRenewOwnerV1(ctx, current.AccountID, current.OwnerMachineID, accessMode); err != nil {
			return LeaseResult{}, err
		}
	}
	auditID, err := s.newID("event")
	if err != nil {
		return LeaseResult{}, err
	}
	lease, err := s.repository.SetLeaseAccessV1(ctx, tunnelstore.SetLeaseAccessV1Input{
		ManagementAccountID: asker, AccountID: current.AccountID, TunnelID: tunnelID, AccessMode: accessMode,
		AuditEventID: auditID, ActorID: request.Actor.ActorID, ActorType: actorType(request.Actor),
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: s.now().UTC(),
	})
	if err != nil {
		return LeaseResult{}, err
	}
	view, err := s.leaseView(ctx, lease)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, lease.ID, lease.Generation)}, nil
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
	result, err := s.repository.StopTunnelLeaseV1(ctx, tunnelstore.StopTunnelLeaseV1Input{
		ManagementAccountID: managementAccount,
		OperationID:         operationID, AuditEventID: auditID, AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID, ActorType: actorType(request.Actor),
		TunnelID: tunnelID, ExpectedGeneration: mutation.ExpectedGeneration, IdempotencyKey: mutation.IdempotencyKey,
		OwnerMachineID: current.OwnerMachineID, OwnerSessionID: current.OwnerSessionID, RequestHash: requestHash[:],
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID, Now: s.now().UTC(),
	})
	if err != nil {
		return StopResult{}, err
	}
	view, err := s.leaseView(ctx, result.Lease)
	if err != nil {
		return StopResult{}, err
	}
	return StopResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, result.Lease.ID, result.Lease.Generation), Replayed: result.Replayed}, nil
}

// Reconcile expires leases and releases owners that missed the reconnect
// grace period. The worker supplies a system actor and this method performs no
// user authorization because it is not an HTTP endpoint.
func (s *Service) Reconcile(ctx context.Context, actorID, correlationID, requestID string) (ReconcileResult, error) {
	if strings.TrimSpace(actorID) == "" || strings.TrimSpace(correlationID) == "" || strings.TrimSpace(requestID) == "" {
		return ReconcileResult{}, fmt.Errorf("%w: reconciliation actor, request ID, and correlation ID are required", ErrInvalidInput)
	}
	now := s.now().UTC()
	result, err := s.repository.ReconcileTunnelLeasesV1(ctx, tunnelstore.ReconcileTunnelLeasesV1Input{
		ActorID: actorID, ActorType: "system", CorrelationID: correlationID, RequestID: requestID,
		Now: now, OwnerGrace: s.ownerGrace, BackgroundOwnerGrace: s.backgroundOwnerGrace, Limit: ReconcileBatchSize,
	})
	if err != nil {
		return ReconcileResult{}, err
	}
	expired, err := s.leaseViews(ctx, result.Expired)
	if err != nil {
		return ReconcileResult{}, err
	}
	ownerLost, err := s.leaseViews(ctx, result.OwnerLost)
	if err != nil {
		return ReconcileResult{}, err
	}
	return ReconcileResult{Expired: expired, OwnerLost: ownerLost, HasMore: result.HasMore}, nil
}

// ObserveReadiness applies a connector/edge observation with the same
// generation CAS used by renew and stop. Once all three dimensions are ready,
// the persistence layer also completes the original create operation.
func (s *Service) ObserveReadiness(ctx context.Context, request tunnelapi.RequestContext, tunnelID string, expectedGeneration int64, allocationState, edgeState, originState string) (LeaseResult, error) {
	if strings.TrimSpace(request.Actor.AccountID) == "" || strings.TrimSpace(request.Actor.ActorID) == "" {
		return LeaseResult{}, tunnelapi.ErrForbidden
	}
	if request.Actor.Role != "system_worker" && request.Actor.Role != "admin" && request.Actor.Role != "edge" {
		if err := s.authorize(request, "write"); err != nil {
			return LeaseResult{}, err
		}
	}
	request, err := s.normalizeRequest(request)
	if err != nil {
		return LeaseResult{}, err
	}
	auditID, err := s.newID("event")
	if err != nil {
		return LeaseResult{}, err
	}
	row, err := s.repository.MarkTunnelLeaseReadyV1(ctx, tunnelstore.MarkTunnelLeaseReadyV1Input{
		AuditEventID: auditID, AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID,
		ActorType: actorType(request.Actor), TunnelID: tunnelID, ExpectedGeneration: expectedGeneration,
		AllocationState: allocationState, EdgeState: edgeState, OriginState: originState,
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: request.Actor.MachineID,
		Now: s.now().UTC(),
	})
	if err != nil {
		return LeaseResult{}, err
	}
	view, err := s.leaseView(ctx, row)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, row.ID, row.Generation)}, nil
}

// ObserveMachineReadiness is the only external readiness mutation for a
// dashboard-dispatched temporary tunnel. The caller must be a machine-authenticated
// actor for the exact owner machine and foreground session, and must present
// the current strong lease ETag. It intentionally reads the lease before the
// transactional readiness CAS so owner identity checks cannot be supplied by
// an untrusted request body alone.
func (s *Service) ObserveMachineReadiness(ctx context.Context, request tunnelapi.RequestContext, tunnelID, operationID, ownerMachineID, ownerSessionID, leaseETag string, expectedGeneration int64, allocationState, edgeState, originState string) (LeaseResult, error) {
	if strings.TrimSpace(request.Actor.AccountID) == "" || strings.TrimSpace(request.Actor.ActorID) == "" || (strings.TrimSpace(request.Actor.MachineID) == "" && strings.TrimSpace(request.Actor.HostID) == "") {
		return LeaseResult{}, tunnelapi.ErrForbidden
	}
	if strings.TrimSpace(ownerMachineID) == "" || strings.TrimSpace(ownerSessionID) == "" || strings.TrimSpace(tunnelID) == "" || strings.TrimSpace(operationID) == "" || expectedGeneration < 1 {
		return LeaseResult{}, fmt.Errorf("%w: readiness identity and generation are required", ErrInvalidInput)
	}
	// The host reports its local app going down and coming back; allocation and edge stay ready.
	if allocationState != "ready" || edgeState != "ready" || (originState != "ready" && originState != "down") {
		return LeaseResult{}, fmt.Errorf("%w: readiness requires ready allocation and edge and an origin that is ready or down", ErrInvalidInput)
	}
	ownerMachineID = strings.TrimSpace(ownerMachineID)
	ownerSessionID = strings.TrimSpace(ownerSessionID)
	if request.Actor.MachineID != ownerMachineID && request.Actor.HostID != ownerMachineID {
		return LeaseResult{}, ErrOwnerDenied
	}
	expectedETag := tunnelapi.ETag(Kind, tunnelID, expectedGeneration)
	if strings.TrimSpace(leaseETag) != expectedETag {
		return LeaseResult{}, tunnelapi.ErrInvalidETag
	}
	if err := s.authorize(request, "write"); err != nil {
		return LeaseResult{}, err
	}
	request, err := s.normalizeRequest(request)
	if err != nil {
		return LeaseResult{}, err
	}
	request, accountErr := s.machineLeaseRequest(ctx, request, tunnelID)
	if accountErr != nil {
		return LeaseResult{}, accountErr
	}

	current, err := s.repository.GetTunnelLeaseV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	if _, authorityErr := s.verifyOwner(ctx, lazyLeaseRecordAuthority(current), current.AccessMode); authorityErr != nil {
		return LeaseResult{}, authorityErr
	}
	operation, err := s.repository.GetTunnelLeaseCreateOperationV1(ctx, request.Actor.AccountID, tunnelID)
	if err != nil {
		return LeaseResult{}, err
	}
	if operation.ID != strings.TrimSpace(operationID) || operation.OperationType != "tunnel.create" || operation.ResourceKind != "tunnel" || !operation.ResourceID.Valid || operation.ResourceID.String != tunnelID {
		return LeaseResult{}, ErrOwnerDenied
	}
	if current.OwnerMachineID != ownerMachineID || current.OwnerSessionID != ownerSessionID {
		return LeaseResult{}, ErrOwnerDenied
	}
	if s.attachmentReadiness == nil {
		return LeaseResult{}, ErrAttachmentNotReady
	}
	if err := s.attachmentReadiness.RequireLeaseAttachmentReady(ctx, request.Actor.AccountID, tunnelID, operationID, ownerMachineID, ownerSessionID); err != nil {
		return LeaseResult{}, errors.Join(ErrAttachmentNotReady, err)
	}
	if current.TerminalState != "active" {
		return LeaseResult{}, tunnelstore.ErrTunnelLeaseTerminal
	}
	if current.Generation != expectedGeneration {
		// A host may not know whether its previous readiness response reached the
		// server. An exact replay after the CAS is therefore successful when the
		// current projection is already the requested ready state. A different
		// owner, session, or lifecycle body remains a normal generation conflict.
		if current.TerminalState == "active" && current.AllocationState == allocationState && current.EdgeState == edgeState && current.OriginState == originState {
			view, viewErr := s.leaseView(ctx, current)
			if viewErr != nil {
				return LeaseResult{}, viewErr
			}
			return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, current.ID, current.Generation)}, nil
		}
		return LeaseResult{}, tunnelstore.ErrGenerationConflict
	}
	auditID, err := s.newID("event")
	if err != nil {
		return LeaseResult{}, err
	}
	row, err := s.repository.MarkTunnelLeaseReadyV1(ctx, tunnelstore.MarkTunnelLeaseReadyV1Input{
		AuditEventID: auditID, AccountID: request.Actor.AccountID, ActorID: request.Actor.ActorID,
		ActorType: actorType(request.Actor), TunnelID: tunnelID, ExpectedGeneration: expectedGeneration,
		AllocationState: allocationState, EdgeState: edgeState, OriginState: originState,
		CorrelationID: request.CorrelationID, RequestID: request.RequestID, SourceMachineID: ownerMachineID,
		Now: s.now().UTC(),
	})
	if err != nil {
		return LeaseResult{}, err
	}
	view, err := s.leaseView(ctx, row)
	if err != nil {
		return LeaseResult{}, err
	}
	return LeaseResult{Tunnel: view, ETag: tunnelapi.ETag(Kind, row.ID, row.Generation)}, nil
}

func (s *Service) leaseView(ctx context.Context, row tunnelstore.TunnelLeaseRecord) (Tunnel, error) {
	views, err := s.leaseViews(ctx, []tunnelstore.TunnelLeaseRecord{row})
	if err != nil {
		return Tunnel{}, err
	}
	return views[0], nil
}

// leaseViews describes a page of temporary tunnels with one query for their domains (a list
// ran two queries per temporary tunnel, 104 for a 50-tunnel page).
func (s *Service) leaseViews(ctx context.Context, rows []tunnelstore.TunnelLeaseRecord) ([]Tunnel, error) {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	var domains map[string][]tunnelv1.DomainView
	if s.domains != nil {
		var err error
		if domains, err = s.domains.LeaseDomains(ctx, ids); err != nil {
			return nil, err
		}
	}
	var viewers map[string]int
	var gated map[string]bool // nil: the repository has no plan test (unit fakes), so the field is left out
	if reader, ok := s.repository.(interface {
		LeaseAccessFacts(context.Context, []string) (map[string]bool, map[string]int, error)
	}); ok {
		var err error
		if gated, viewers, err = reader.LeaseAccessFacts(ctx, ids); err != nil {
			return nil, err
		}
	}
	out := make([]Tunnel, 0, len(rows))
	for _, row := range rows {
		view := leaseView(row)
		if gated != nil {
			view.EffectiveAccess = view.AccessMode
		}
		if count, ok := viewers[row.ID]; ok {
			view.AllowedViewers = &count
		}
		if gated[row.ID] {
			view.EffectiveAccess, view.UpgradeURL = tunnelshared.EffectiveAccessSignInFree, planlimits.BillingURL()
		}
		if found := domains[row.ID]; found != nil {
			view.Domains = found
		}
		out = append(out, view)
	}
	return out, nil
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

func leaseView(row tunnelstore.TunnelLeaseRecord) Tunnel {
	endpoint := row.Endpoint
	mode := row.EdgeMode
	if mode == "" {
		mode = tunnelstore.EdgeModeManaged
	}
	if row.PublicEndpoint != nil {
		endpoint = *row.PublicEndpoint
	}
	edgeState := row.EdgeState
	if row.ManagedRoutePending && edgeState == "ready" {
		edgeState = "pending"
	}
	if edgeState == "released" {
		edgeState = "down"
	}
	originState := row.OriginState
	if originState == "degraded" || originState == "down" {
		originState = "unavailable"
	}
	endpointState := EndpointReady
	if mode == tunnelstore.EdgeModeSelfhost && endpoint == "" {
		endpointState = EndpointCustomDomainNotReady
	}
	allocationState := row.AllocationState
	if mode == tunnelstore.EdgeModeSelfhost && endpoint == "" {
		allocationState = "pending"
	}
	state := "connecting"
	switch row.TerminalState {
	case "owner_lost":
		state = "owner_disconnected"
	case "expired":
		state = "expired"
	case "stopped", "failed":
		state = "stopped"
	default:
		switch {
		case allocationState != "ready":
			state = "allocating"
		case edgeState == "ready" && originState == "unavailable":
			// The temporary tunnel is attached and its edge works, but the local app is not running.
			state = "origin_unavailable"
		case edgeState != "ready" || originState != "ready":
			state = "connecting"
		default:
			state = "ready"
		}
	}
	if state == "owner_disconnected" || state == "expired" || state == "stopped" {
		endpoint, endpointState = "", EndpointEnded
	}
	view := Tunnel{
		ID: row.ID, Name: row.Name, AccountID: row.AccountID, ActorID: row.ActorID, Generation: row.Generation, ETag: tunnelapi.ETag(Kind, row.ID, row.Generation),
		OwnerMachineID: row.OwnerMachineID, OwnerSessionID: row.OwnerSessionID, OwnerSessionKind: row.OwnerSessionKind,
		Target: Target{Scheme: row.TargetScheme, Address: row.TargetAddress, HostHeader: row.HostHeader.String}, AccessMode: row.AccessMode,
		Endpoint: endpoint, EndpointState: endpointState, LeaseDeadline: row.LeaseDeadline.UTC(), UserDeadline: nil,
		State: state, AllocationState: allocationState, EdgeState: edgeState, OriginState: originState,
		CreatedAt: row.CreatedAt.UTC(), LastRenewedAt: row.LastRenewedAt.UTC(), Domains: make([]tunnelv1.DomainView, 0),
		RouteID: row.TunnelRouteID, Permanent: row.Converted,
	}
	if row.UserDeadline.Valid {
		deadline := row.UserDeadline.Time.UTC()
		view.UserDeadline = &deadline
	}
	return view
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
		AccessMode       string     `json:"access_mode,omitempty"`
		ExpiresAt        *time.Time `json:"expires_at"`
		Domains          []string   `json:"domains"`
	}{input.OwnerMachineID, input.OwnerSessionID, input.OwnerSessionKind, input.Target, input.AccessMode, input.ExpiresAt, input.Domains}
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

type leaseCursor struct {
	Version   int       `json:"version"`
	Kind      string    `json:"kind"`
	AccountID string    `json:"account_id"`
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

const leaseCursorVersion = 1

type cursorCodec struct{ key []byte }

func newCursorCodec(key []byte) (*cursorCodec, error) {
	if len(key) < 32 {
		return nil, errors.New("temporary tunnel cursor key must contain at least 32 bytes")
	}
	return &cursorCodec{key: append([]byte(nil), key...)}, nil
}

func (c *cursorCodec) Encode(value leaseCursor) (string, error) {
	if value.AccountID == "" || value.ID == "" || value.CreatedAt.IsZero() {
		return "", tunnelapi.ErrInvalidCursor
	}
	value.Version = leaseCursorVersion
	value.Kind = cursorKind
	payload, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	if len(payload) > maxLeaseCursorPayload {
		return "", tunnelapi.ErrInvalidCursor
	}
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write(payload)
	raw := base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(raw) > maxLeaseCursorEncoded {
		return "", tunnelapi.ErrInvalidCursor
	}
	return raw, nil
}

func (c *cursorCodec) Decode(raw, accountID string) (leaseCursor, error) {
	if len(raw) == 0 || len(raw) > maxLeaseCursorEncoded {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(payload) == 0 || len(payload) > maxLeaseCursorPayload {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(signature) != sha256.Size {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write(payload)
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	var value leaseCursor
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || decoder.Decode(&struct{}{}) != io.EOF || value.Version != leaseCursorVersion || value.Kind != cursorKind || value.AccountID != accountID || value.ID == "" || value.CreatedAt.IsZero() {
		return leaseCursor{}, tunnelapi.ErrInvalidCursor
	}
	return value, nil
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
func (s *Service) verifyRenewOwner(ctx context.Context, current tunnelstore.TunnelLeaseRecord) (bool, error) {
	foreground := current.OwnerSessionKind == "foreground" || (current.OwnerSessionKind == "local_lease" && !current.UserDeadline.Valid)
	if !foreground {
		return s.verifyOwner(ctx, lazyLeaseRecordAuthority(current), current.AccessMode)
	}
	return s.repository.VerifyTunnelLeaseRenewOwnerV1(ctx, current.AccountID, current.OwnerMachineID, current.AccessMode)
}

func (s *Service) verifyOwner(ctx context.Context, b tunnelstore.LazyLeaseAuthority, mode string) (bool, error) {
	if b.OwnerSessionKind != "lazy_runtime" {
		return s.repository.VerifyTunnelLeaseOwnerV1(ctx, b.AccountID, b.MachineID, mode)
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

func workspaceCursorPrincipal(ctx context.Context, account string) string {
	if scope, ok := workspace.FromContext(ctx); ok {
		return workspace.InventoryCursorPrincipal(ctx, account+"\x1f"+scope.ID)
	}
	return workspace.InventoryCursorPrincipal(ctx, account)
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
