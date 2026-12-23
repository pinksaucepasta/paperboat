package previewtunnelstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrPreviewLeaseOperationInProgress = errors.New("preview lease operation is already in progress")
	ErrPreviewLeaseTerminal            = errors.New("preview lease is already terminal")
	ErrPreviewLeaseExpired             = errors.New("preview lease deadline has passed")
	ErrPreviewLeaseDeadlineExceeded    = errors.New("preview lease deadline exceeds user deadline")
	ErrOwnerNotFound                   = errors.New("preview lease owner is not owned by this account")
	ErrEndpointConflict                = errors.New("preview lease endpoint conflict")
	ErrSelfhostPreviewDomainRequired   = fmt.Errorf("%w: self-hosted-only tunnel pools cannot serve a Paperboat-managed preview URL; configure a custom preview domain, or select managed edge mode", ErrInvalidInput)
)

// DomainQuarantine is how long a released preview or tunnel domain stays held before anyone can claim it.
const DomainQuarantine = 7 * 24 * time.Hour

// EdgeMode selects managed or self-hosted publication edges.
type EdgeMode string

const (
	EdgeModeManaged  EdgeMode = "managed-only"
	EdgeModeSelfhost EdgeMode = "self-hosted-only"
)

// PreviewLeaseRecord combines the stable lease row with its lifecycle sidecar.
// Generation is deliberately not exposed by the v1 resource schema, but is
// required for strong HTTP ETags and all lease mutations.
type PreviewLeaseRecord struct {
	dbsqlc.PreviewLease
	// PublicEndpoint is a presentation projection; Endpoint remains activation identity.
	PublicEndpoint      *string
	EdgeMode            EdgeMode
	ManagedRoutePending bool
	// TunnelID is the tunnel this preview was made permanent as.
	TunnelID string
}

type CreatePreviewLeaseV1Input struct {
	OperationID      string
	LeaseID          string
	AuditEventID     string
	AccountID        string
	ActorID          string
	ActorType        string
	OwnerMachineID   string
	OwnerSessionID   string
	OwnerSessionKind string
	TargetScheme     string
	TargetAddress    string
	HostHeader       sql.NullString
	AccessMode       string
	Endpoint         string
	LeaseDeadline    time.Time
	UserDeadline     sql.NullTime
	RequestHash      []byte
	IdempotencyKey   string
	CorrelationID    string
	RequestID        string
	SourceMachineID  string
	Now              time.Time
	Domains          []PreviewDomainCreateRequest
}

type CreatePreviewLeaseV1Result struct {
	Lease     PreviewLeaseRecord
	Operation dbsqlc.Operation
	Replayed  bool
}

type RenewPreviewLeaseV1Input struct {
	OperationID        string
	AuditEventID       string
	AccountID          string
	ActorID            string
	ActorType          string
	PreviewID          string
	OwnerMachineID     string
	OwnerSessionID     string
	ExpectedGeneration int64
	LeaseDeadline      time.Time
	RequestHash        []byte
	IdempotencyKey     string
	CorrelationID      string
	RequestID          string
	SourceMachineID    string
	Now                time.Time
}

type RenewPreviewLeaseV1Result struct {
	Lease     PreviewLeaseRecord
	Operation dbsqlc.Operation
	Replayed  bool
}

type StopPreviewLeaseV1Input struct {
	ManagementAccountID string
	OperationID         string
	AuditEventID        string
	AccountID           string
	ActorID             string
	ActorType           string
	PreviewID           string
	OwnerMachineID      string
	OwnerSessionID      string
	ExpectedGeneration  int64
	RequestHash         []byte
	IdempotencyKey      string
	CorrelationID       string
	RequestID           string
	SourceMachineID     string
	Now                 time.Time
}

type StopPreviewLeaseV1Result struct {
	Lease    PreviewLeaseRecord
	Replayed bool
}

type MarkPreviewLeaseReadyV1Input struct {
	AuditEventID       string
	AccountID          string
	ActorID            string
	ActorType          string
	PreviewID          string
	ExpectedGeneration int64
	AllocationState    string
	EdgeState          string
	OriginState        string
	CorrelationID      string
	RequestID          string
	SourceMachineID    string
	Now                time.Time
}

// MarkPreviewLeaseDispatchUncertainV1Input records that the server could not
// determine whether the host received the one-shot dispatch. The lease stays
// active and pending so a replay can reuse the same operation and lease.
type MarkPreviewLeaseDispatchUncertainV1Input struct {
	AuditEventID    string
	AccountID       string
	ActorID         string
	ActorType       string
	PreviewID       string
	ErrorCode       string
	CorrelationID   string
	RequestID       string
	SourceMachineID string
	Now             time.Time
}

type ReconcilePreviewLeasesV1Input struct {
	ActorID       string
	ActorType     string
	CorrelationID string
	RequestID     string
	Now           time.Time
	OwnerGrace    time.Duration
	// BackgroundOwnerGrace is how long a background preview (host-owned, with a user deadline)
	// survives without an owner heartbeat, so a restarting host runtime can resume it.
	BackgroundOwnerGrace time.Duration
	Limit                int32
}

type ReconcilePreviewLeasesV1Result struct {
	Expired   []PreviewLeaseRecord
	OwnerLost []PreviewLeaseRecord
	HasMore   bool
}

var ErrPreviewPublicationDenied = errors.New("machine management does not authorize public publication")

// Twin of tunnelv1 verifyHostWithQueries, kept separate: a preview host must be online, a tunnel host needs an identity key; the creation transaction locks the machine before evaluating this predicate.
const previewMachineAuthoritySQL = `SELECT m.user_id<>$1 OR m.owner_team_id IS NOT NULL
 FROM paperboat.user_machines m WHERE m.id=$2 AND (NOT $3::boolean OR (m.state='online' AND m.online))
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 AND m.configured_capabilities @> ARRAY['preview_launch']::text[]
 AND paperboat.machine_capability_allowed($1,m.id,'preview_manage')`

func verifyPreviewMachineAuthority(row interface{ Scan(...any) error }, accessMode string) (bool, error) {
	var shared bool
	if err := row.Scan(&shared); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return false, ErrOwnerNotFound
		}
		return false, err
	}
	if shared && accessMode == "public" {
		return false, ErrPreviewPublicationDenied
	}
	return shared, nil
}
func (s *Store) VerifyPreviewLeaseOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return verifyWorkspacePreviewMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, true)
}

// VerifyPreviewLeaseRenewOwnerV1 is the renewal check for a lease that already exists: the owner machine
// may be offline (asleep) and not yet back online when its first renew after a wake arrives; revoked,
// deleted or unauthorized owners are still refused.
func (s *Store) VerifyPreviewLeaseRenewOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return verifyWorkspacePreviewMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, false)
}

// ResolvePreviewLeaseMachineAccountV1 proves the enrollment issuer and exact
// target before selecting the independent resource owner. It also permits
// reading/stopping a revoked lease so its machine can clean up.
func (s *Store) ResolvePreviewLeaseMachineAccountV1(ctx context.Context, issuer, machine, preview string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT p.account_id FROM paperboat.preview_leases p JOIN paperboat.user_machines m ON m.id=p.owner_machine_id WHERE p.id=$1 AND m.id=$2 AND m.user_id=$3 AND m.deleted_at IS NULL AND (NOT $4 OR paperboat.workspace_preview_management_allowed($3,$5,p.id))`, preview, machine, issuer, selected, nullableText(ws.TeamID)).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrOwnerNotFound
	}
	return account, err
}

func (s *Store) ResolvePreviewManagementAccountV1(ctx context.Context, actor, preview string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT account_id FROM paperboat.preview_leases WHERE id=$2 AND paperboat.preview_management_allowed($1,id) AND (NOT $3 OR paperboat.workspace_preview_management_allowed($1,$4,id))`, actor, preview, selected, nullableText(ws.TeamID)).Scan(&account)
	return account, translate(err)
}

// GetPreviewLeaseV1 returns only the account-scoped row. A missing row and a
// row belonging to another account intentionally have the same error.
func (s *Store) GetPreviewLeaseV1(ctx context.Context, accountID, previewID string) (PreviewLeaseRecord, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(previewID) == "" {
		return PreviewLeaseRecord{}, fmt.Errorf("%w: account and preview IDs are required", ErrInvalidInput)
	}
	row, err := s.db.Queries().GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: previewID, AccountID: accountID})
	if err != nil {
		return PreviewLeaseRecord{}, translate(err)
	}
	if scope, selected := workspace.FromContext(ctx); selected {
		if row.OwnerTeamID.Valid {
			if row.OwnerTeamID.String != scope.TeamID {
				return PreviewLeaseRecord{}, ErrNotFound
			}
		} else if scope.TeamID != "" {
			var bound bool
			if err := s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='preview' AND resource_id=$2 AND owner_account=$3 AND active)`, scope.TeamID, row.ID, row.AccountID).Scan(&bound); err != nil {
				return PreviewLeaseRecord{}, err
			}
			if !bound {
				return PreviewLeaseRecord{}, ErrNotFound
			}
		}
	}
	records := []PreviewLeaseRecord{previewLeaseRecordFromRow(row)}
	if err := s.decoratePreviewEndpoints(ctx, records); err != nil {
		return PreviewLeaseRecord{}, err
	}
	return records[0], nil
}

type ListPreviewLeasesV1Input struct {
	AccountID      string
	AfterCreatedAt sql.NullTime
	AfterID        sql.NullString
	Limit          int32
}

// ListPreviewLeasesV1 is the twin of tunnelv1 SQLRepository.List: manageable_preview_ids and manageable_tunnel_ids stay separate (different base tables, same rule CTEs); a filter or policy change lands in both.
func (s *Store) ListPreviewLeasesV1(ctx context.Context, input ListPreviewLeasesV1Input) ([]PreviewLeaseRecord, error) {
	if strings.TrimSpace(input.AccountID) == "" || input.Limit < 1 || input.Limit > 201 {
		return nil, ErrInvalidInput
	}
	if input.AfterCreatedAt.Valid != input.AfterID.Valid {
		return nil, fmt.Errorf("%w: list cursor must contain both timestamp and ID", ErrInvalidInput)
	}
	ws, selected := workspace.FromContext(ctx)
	filters := workspace.InventoryFiltersFromContext(ctx)
	rows, err := s.db.Queries().ListPreviewLeasesV1(ctx, dbsqlc.ListPreviewLeasesV1Params{
		AccountID: input.AccountID, AfterCreatedAt: input.AfterCreatedAt, AfterID: input.AfterID, RowLimit: input.Limit, WorkspaceSet: selected, WorkspaceTeamID: nullableText(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	})
	if err != nil {
		return nil, translate(err)
	}
	items := make([]PreviewLeaseRecord, 0, len(rows))
	for _, row := range rows {
		items = append(items, previewLeaseRecordFromRow(dbsqlc.PreviewLease(row)))
	}
	if err := s.decoratePreviewEndpoints(ctx, items); err != nil {
		return nil, err
	}
	return items, nil
}

// CountPreviewLeasesV1 is how many previews ListPreviewLeasesV1 pages through for the account with the request's
// workspace and filters.
func (s *Store) CountPreviewLeasesV1(ctx context.Context, accountID string) (int, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, ErrInvalidInput
	}
	ws, selected := workspace.FromContext(ctx)
	filters := workspace.InventoryFiltersFromContext(ctx)
	total, err := s.db.Queries().CountPreviewLeasesV1(ctx, dbsqlc.CountPreviewLeasesV1Params{
		AccountID: accountID, WorkspaceSet: selected, WorkspaceTeamID: nullableText(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	})
	return int(total), translate(err)
}

func (s *Store) CreatePreviewLeaseV1(ctx context.Context, input CreatePreviewLeaseV1Input) (CreatePreviewLeaseV1Result, error) {
	if err := validateCreatePreviewLeaseV1(input); err != nil {
		return CreatePreviewLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	var result CreatePreviewLeaseV1Result
	// The owner machine's write lock, before the transaction: this transaction writes the machine's route assignments,
	// which its runtime attach writes too.
	unlock, lockErr := endpoints.LockMachine(ctx, input.OwnerMachineID)
	if lockErr != nil {
		return CreatePreviewLeaseV1Result{}, lockErr
	}
	defer unlock()
	// The team fence protects grants and membership, and the machine lock protects the host
	// authorization and orders this create against carrier writes across server processes.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ws, selected := workspace.FromContext(ctx)
		if err := teams.LockFor(ctx, tx, ws.TeamID); err != nil {
			return err
		}
		var machineID string
		if err := tx.QueryRow(ctx, `SELECT id FROM user_machines WHERE id=$1 FOR NO KEY UPDATE`, input.OwnerMachineID).Scan(&machineID); errors.Is(err, pgx.ErrNoRows) {
			return ErrOwnerNotFound
		} else if err != nil {
			return err
		}
		if selected {
			var actorID string
			if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' FOR SHARE`, input.AccountID).Scan(&actorID); errors.Is(err, pgx.ErrNoRows) {
				return workspace.ErrForbidden
			} else if err != nil {
				return err
			}
			if err := workspace.ValidateTx(ctx, tx, input.AccountID, ws); err != nil {
				return err
			}
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT workspace_publisher_host_capability_allowed($1,$2,$3,'preview_manage')`, input.AccountID, nullableText(ws.TeamID), input.OwnerMachineID).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrOwnerNotFound
			}
			if err := RequireWorkspacePublisherEntitlementTx(ctx, tx, ws.TeamID); err != nil {
				return err
			}
		}
		if len(input.Domains) == 0 {
			var only bool
			if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode($1,$2)='self-hosted-only'`, input.AccountID, nullableText(ws.TeamID)).Scan(&only); err != nil {
				return err
			}
			if only {
				return ErrSelfhostPreviewDomainRequired
			}
		}
		if input.OwnerSessionKind == "lazy_runtime" {
			if input.AccessMode == "public" {
				return ErrPreviewPublicationDenied
			}
			if _, err := VerifyLazyPreviewLeaseTx(ctx, tx, LazyLeaseAuthority{AccountID: input.AccountID, MachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID, OwnerSessionKind: input.OwnerSessionKind, TargetScheme: input.TargetScheme, TargetAddress: input.TargetAddress, Endpoint: input.Endpoint, ActivationID: input.IdempotencyKey}); err != nil {
				return err
			}
		} else if _, err := verifyPreviewMachineAuthority(tx.QueryRow(ctx, previewMachineAuthoritySQL, input.AccountID, input.OwnerMachineID, true), input.AccessMode); err != nil {
			return err
		}
		q := tx.Queries()
		operation, replayed, err := BeginOperation(ctx, q, dbsqlc.CreatePreviewTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "preview.create", ResourceKind: "preview_lease",
			Phase: "persisting", State: "running", Progress: 15, Outcome: "unchanged",
			CorrelationID: input.CorrelationID,
		}, false)
		if err == nil && replayed {
			if !operation.ResourceID.Valid {
				return ErrPreviewLeaseOperationInProgress
			}
			lease, getErr := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: operation.ResourceID.String, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			if selected && lease.OwnerTeamID != nullableText(ws.TeamID) {
				return ErrIdempotencyConflict
			}
			if lease.OwnerSessionKind != input.OwnerSessionKind {
				return ErrIdempotencyConflict
			}
			result = CreatePreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(lease), Operation: operation, Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		// A new preview past the plan's active previews-and-tunnels limit is refused; a replay
		// of an existing one (above) never is.
		if err := planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, planlimits.Publications); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
			return err
		}
		_, err = q.CreatePreviewLease(ctx, dbsqlc.CreatePreviewLeaseParams{
			ID: input.LeaseID, Endpoint: input.Endpoint,
			AccountID: input.AccountID, OwnerTeamID: nullableText(ws.TeamID), ActorID: input.ActorID, OwnerMachineID: input.OwnerMachineID,
			OwnerSessionID: input.OwnerSessionID, OwnerSessionKind: input.OwnerSessionKind, TargetScheme: input.TargetScheme,
			TargetAddress: input.TargetAddress, HostHeader: input.HostHeader, AccessMode: input.AccessMode,
			LeaseDeadline: input.LeaseDeadline, UserDeadline: input.UserDeadline,
			AllocationState: "pending", EdgeState: "pending", OriginState: "unknown", Now: now,
		})
		if err != nil {
			return translatePreviewLeaseCreateError(err)
		}
		if err := endpoints.RegisterPreviewTx(ctx, tx, endpoints.Preview{LeaseID: input.LeaseID, AccountID: input.AccountID, OwnerTeamID: ws.TeamID, AgentMachineID: input.OwnerMachineID, AccessMode: input.AccessMode, Endpoint: input.Endpoint}); err != nil {
			return err
		}
		if selected && ws.TeamID != "" {
			if err := BindWorkspacePublisherTx(ctx, tx, ws.TeamID, "preview", input.LeaseID, input.AccountID); err != nil {
				return err
			}
		}
		lease, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.LeaseID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if len(input.Domains) > 0 {
			if s.previewDomains == nil {
				return fmt.Errorf("%w: preview domain persistence is unavailable", ErrInvalidInput)
			}
			if err := s.previewDomains.CreateForPreviewTx(ctx, tx, PreviewDomainBatchInput{
				AccountID: input.AccountID, PreviewID: input.LeaseID, PreviewGeneration: lease.Generation,
				StableEndpoint: input.Endpoint, Domains: append([]PreviewDomainCreateRequest(nil), input.Domains...),
				ActorID: input.ActorID, ActorType: input.ActorType, RequestID: input.RequestID,
				CorrelationID: input.CorrelationID, Now: now,
			}); err != nil {
				return err
			}
		}
		operation, err = q.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
			ResourceID: sql.NullString{String: input.LeaseID, Valid: true}, Phase: "connecting", State: "running",
			Progress: 60, Outcome: "changed", ResultReference: sql.NullString{String: input.LeaseID, Valid: true},
			UpdatedAt: now, CompletedAt: sql.NullTime{}, ID: operation.ID,
		})
		if err != nil {
			return translate(err)
		}
		if err := insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.started", ChangeType: "create", Outcome: "changed", ResourceID: input.LeaseID,
			IdempotencyKey: input.IdempotencyKey, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{
				"access_mode": input.AccessMode, "allocation_state": "pending", "persistent": false,
			}, CreatedAt: now,
		}); err != nil {
			return err
		}
		result = CreatePreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(lease), Operation: operation}
		return nil
	})
	if err == nil {
		records := []PreviewLeaseRecord{result.Lease}
		err = s.decoratePreviewEndpoints(ctx, records)
		result.Lease = records[0]
	}
	return result, err
}

func (s *Store) RenewPreviewLeaseV1(ctx context.Context, input RenewPreviewLeaseV1Input) (RenewPreviewLeaseV1Result, error) {
	if err := validateRenewPreviewLeaseV1(input); err != nil {
		return RenewPreviewLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	var result RenewPreviewLeaseV1Result
	// The operation key is unique and advancing the generation locks the lease
	// with an owner/session/generation CAS. Keep the lease, domains and
	// certificates in that transaction while competing renewals queue on the CAS.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, selected := workspace.FromContext(ctx); selected {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			if err := s.authorizeWorkspacePreviewTx(ctx, tx, input.ActorID, input.PreviewID); err != nil {
				return err
			}
		}
		q := tx.Queries()
		operation, replayed, err := BeginOperation(ctx, q, dbsqlc.CreatePreviewTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "preview.renew", ResourceKind: "preview_lease",
			ResourceID: sql.NullString{String: input.PreviewID, Valid: true}, Phase: "persisting", State: "running",
			Progress: 20, Outcome: "unchanged", CorrelationID: input.CorrelationID,
		}, true)
		if err == nil && replayed {
			lease, getErr := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			result = RenewPreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(lease), Operation: operation, Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		current, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.TerminalState != "active" {
			return ErrPreviewLeaseTerminal
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		if !input.LeaseDeadline.After(now) {
			return ErrPreviewLeaseExpired
		}
		if current.UserDeadline.Valid && input.LeaseDeadline.After(current.UserDeadline.Time) {
			return ErrPreviewLeaseDeadlineExceeded
		}
		if _, err := q.AdvancePreviewLeaseLifecycleV1(ctx, dbsqlc.AdvancePreviewLeaseLifecycleV1Params{
			OwnerLastSeenAt: now, PreviewID: input.PreviewID, AccountID: input.AccountID,
			OwnerMachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID,
			ExpectedGeneration: input.ExpectedGeneration,
		}); errors.Is(err, pgx.ErrNoRows) {
			return ErrGenerationConflict
		} else if err != nil {
			return translate(err)
		}
		if err := q.RenewPreviewLeaseV1(ctx, dbsqlc.RenewPreviewLeaseV1Params{
			LeaseDeadline: input.LeaseDeadline, Now: now, ID: input.PreviewID, AccountID: input.AccountID,
		}); err != nil {
			return translate(err)
		}
		lease, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if _, err := q.AdvancePreviewDomainTargetGenerationV1(ctx, dbsqlc.AdvancePreviewDomainTargetGenerationV1Params{
			NewPreviewGeneration: lease.Generation, Now: now, PreviewID: input.PreviewID,
			AccountID: input.AccountID, PreviousPreviewGeneration: current.Generation,
		}); err != nil {
			return translate(err)
		}
		expiresAt := lease.LeaseDeadline
		if lease.UserDeadline.Valid && lease.UserDeadline.Time.Before(expiresAt) {
			expiresAt = lease.UserDeadline.Time
		}
		if _, err := tunnelcert.RebindPreviewCertificatesTx(ctx, tx, input.AccountID, input.PreviewID, uint64(current.Generation), uint64(lease.Generation), expiresAt, now); err != nil {
			return translate(err)
		}
		operation, err = q.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
			ResourceID: sql.NullString{String: input.PreviewID, Valid: true}, Phase: "ready", State: "succeeded",
			Progress: 100, Outcome: "changed", ResultReference: sql.NullString{String: input.PreviewID, Valid: true},
			UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID,
		})
		if err != nil {
			return translate(err)
		}
		result = RenewPreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(lease), Operation: operation}
		// Only a person's renewal is an audit event; the host's automatic renewals are operational.
		if input.ActorType != "user" {
			return nil
		}
		return insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.renewed", ChangeType: "renew", Outcome: "changed", ResourceID: input.PreviewID,
			IdempotencyKey: input.IdempotencyKey, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"lease_deadline": input.LeaseDeadline.UTC()}, CreatedAt: now,
		})
	})
	if err == nil {
		records := []PreviewLeaseRecord{result.Lease}
		err = s.decoratePreviewEndpoints(ctx, records)
		result.Lease = records[0]
	}
	return result, err
}

func (s *Store) StopPreviewLeaseV1(ctx context.Context, input StopPreviewLeaseV1Input) (StopPreviewLeaseV1Result, error) {
	if err := validateStopPreviewLeaseV1(input); err != nil {
		return StopPreviewLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	var result StopPreviewLeaseV1Result
	// Read committed: AdvancePreviewLeaseLifecycleV1 is the lease's owner/session/generation CAS (it locks the row and
	// re-checks them on the newest version), the operation key is unique, and the domain and certificate withdrawals are
	// fenced by the generation it yields, as in RenewPreviewLeaseV1.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = StopPreviewLeaseV1Result{}
		if _, selected := workspace.FromContext(ctx); selected {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			actor := input.ManagementAccountID
			if actor == "" {
				actor = input.ActorID
			}
			if err := s.authorizeWorkspacePreviewTx(ctx, tx, actor, input.PreviewID); err != nil {
				return err
			}
		}
		if input.ManagementAccountID != "" {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			var allowed bool
			ws, selected := workspace.FromContext(ctx)
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM preview_leases WHERE id=$1 AND account_id=$2 AND preview_management_allowed($3,id) AND (NOT $4 OR workspace_preview_management_allowed($3,$5,id)))`, input.PreviewID, input.AccountID, input.ManagementAccountID, selected, nullableText(ws.TeamID)).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrNotFound
			}
		}
		q := tx.Queries()
		operation, replayed, err := BeginOperation(ctx, q, dbsqlc.CreatePreviewTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "preview.stop", ResourceKind: "preview_lease",
			ResourceID: sql.NullString{String: input.PreviewID, Valid: true}, Phase: "persisting", State: "running",
			Progress: 50, Outcome: "unchanged", CorrelationID: input.CorrelationID,
		}, true)
		if err == nil && replayed {
			current, getErr := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			result = StopPreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(current), Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		current, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.TerminalState != "active" {
			operation, err = q.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
				ResourceID: sql.NullString{String: input.PreviewID, Valid: true}, Phase: "ready", State: "succeeded",
				Progress: 100, Outcome: "unchanged", ResultReference: sql.NullString{String: input.PreviewID, Valid: true},
				UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID,
			})
			if err != nil {
				return translate(err)
			}
			result = StopPreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(current), Replayed: true}
			return nil
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		if _, err := q.AdvancePreviewLeaseLifecycleV1(ctx, dbsqlc.AdvancePreviewLeaseLifecycleV1Params{
			OwnerLastSeenAt: current.OwnerLastSeenAt, PreviewID: input.PreviewID, AccountID: input.AccountID,
			OwnerMachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID,
			ExpectedGeneration: input.ExpectedGeneration,
		}); errors.Is(err, pgx.ErrNoRows) {
			return ErrGenerationConflict
		} else if err != nil {
			return translate(err)
		}
		if err := q.StopPreviewLeaseV1(ctx, dbsqlc.StopPreviewLeaseV1Params{
			Now: sql.NullTime{Time: now, Valid: true}, ID: input.PreviewID, AccountID: input.AccountID,
		}); err != nil {
			return translate(err)
		}
		stopped, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if _, err := q.WithdrawPreviewDomainsV1(ctx, dbsqlc.WithdrawPreviewDomainsV1Params{
			QuarantineUntil: sql.NullTime{Time: now.Add(DomainQuarantine), Valid: true},
			Now:             sql.NullTime{Time: now, Valid: true}, PreviewID: input.PreviewID, AccountID: input.AccountID,
			TerminalPreviewGeneration: stopped.Generation,
		}); err != nil {
			return translate(err)
		}
		if _, err := tunnelcert.RevokePreviewCertificatesTx(ctx, tx, input.AccountID, input.PreviewID, now); err != nil {
			return translate(err)
		}
		key := input.IdempotencyKey
		if key == "" {
			key = "preview.stop:" + input.PreviewID
		}
		if err := insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.stopped", ChangeType: "stop", Outcome: "changed", ResourceID: input.PreviewID,
			IdempotencyKey: key, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"endpoint_released": true}, CreatedAt: now,
		}); err != nil {
			return err
		}
		if _, err = q.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
			ResourceID: sql.NullString{String: input.PreviewID, Valid: true}, Phase: "ready", State: "succeeded",
			Progress: 100, Outcome: "changed", ResultReference: sql.NullString{String: input.PreviewID, Valid: true},
			UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID,
		}); err != nil {
			return translate(err)
		}
		result = StopPreviewLeaseV1Result{Lease: previewLeaseRecordFromRow(stopped)}
		return nil
	})
	if err == nil {
		records := []PreviewLeaseRecord{result.Lease}
		err = s.decoratePreviewEndpoints(ctx, records)
		result.Lease = records[0]
	}
	return result, err
}

func (s *Store) MarkPreviewLeaseReadyV1(ctx context.Context, input MarkPreviewLeaseReadyV1Input) (PreviewLeaseRecord, error) {
	if err := validateMarkPreviewLeaseReadyV1(input); err != nil {
		return PreviewLeaseRecord{}, err
	}
	now := input.Now.UTC()
	var result PreviewLeaseRecord
	// Read committed: AdvancePreviewLeaseReadinessV1 is the lease's generation CAS (it locks the row and re-checks the
	// expected generation on the newest version), and the domain and certificate rebinds below are fenced by the
	// generations it produced, as in RenewPreviewLeaseV1.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = PreviewLeaseRecord{}
		q := tx.Queries()
		current, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.TerminalState != "active" {
			result = previewLeaseRecordFromRow(current)
			return nil
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		rows, err := q.AdvancePreviewLeaseReadinessV1(ctx, dbsqlc.AdvancePreviewLeaseReadinessV1Params{
			PreviewID: input.PreviewID, AccountID: input.AccountID, ExpectedGeneration: input.ExpectedGeneration,
		})
		if err != nil {
			return translate(err)
		}
		if rows != 1 {
			return ErrGenerationConflict
		}
		if err := q.MarkPreviewLeaseReadyV1(ctx, dbsqlc.MarkPreviewLeaseReadyV1Params{
			AllocationState: input.AllocationState, EdgeState: input.EdgeState, OriginState: input.OriginState,
			Now: sql.NullTime{Time: now, Valid: true}, ID: input.PreviewID, AccountID: input.AccountID,
		}); err != nil {
			return translate(err)
		}
		updated, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if _, err := q.AdvancePreviewDomainTargetGenerationV1(ctx, dbsqlc.AdvancePreviewDomainTargetGenerationV1Params{
			NewPreviewGeneration: updated.Generation, Now: now, PreviewID: input.PreviewID,
			AccountID: input.AccountID, PreviousPreviewGeneration: current.Generation,
		}); err != nil {
			return translate(err)
		}
		expiresAt := updated.LeaseDeadline
		if updated.UserDeadline.Valid && updated.UserDeadline.Time.Before(expiresAt) {
			expiresAt = updated.UserDeadline.Time
		}
		if _, err := tunnelcert.RebindPreviewCertificatesTx(ctx, tx, input.AccountID, input.PreviewID, uint64(current.Generation), uint64(updated.Generation), expiresAt, now); err != nil {
			return translate(err)
		}
		result = previewLeaseRecordFromRow(updated)
		if updated.AllocationState == "failed" {
			if err := failPreviewLeaseCreateOperation(ctx, q, input.AccountID, input.PreviewID, "preview_allocation_failed", now); err != nil {
				return err
			}
			return insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
				ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.failed", ChangeType: "state", Outcome: "changed", ResourceID: input.PreviewID,
				IdempotencyKey: "tunnel.failed:" + input.PreviewID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"allocation_state": "failed"}, CreatedAt: now,
			})
		}
		if updated.AllocationState == "ready" && updated.EdgeState == "ready" && updated.OriginState == "ready" {
			if err := completePreviewLeaseCreateOperation(ctx, q, input.AccountID, input.PreviewID, now); err != nil {
				return err
			}
			return insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
				ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.published", ChangeType: "state", Outcome: "changed", ResourceID: input.PreviewID,
				IdempotencyKey: "tunnel.published:" + input.PreviewID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"allocation_state": "ready", "edge_state": "ready", "origin_state": "ready"}, CreatedAt: now,
			})
		}
		return nil
	})
	if err == nil {
		records := []PreviewLeaseRecord{result}
		err = s.decoratePreviewEndpoints(ctx, records)
		result = records[0]
	}
	return result, err
}

// MarkPreviewLeaseDispatchUncertainV1 is deliberately separate from
// readiness. A transport timeout is not evidence of edge/origin readiness and
// must never advance the lease generation or complete the create operation.
func (s *Store) MarkPreviewLeaseDispatchUncertainV1(ctx context.Context, input MarkPreviewLeaseDispatchUncertainV1Input) error {
	if strings.TrimSpace(input.AuditEventID) == "" || strings.TrimSpace(input.AccountID) == "" || strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) || strings.TrimSpace(input.PreviewID) == "" || strings.TrimSpace(input.ErrorCode) == "" || strings.TrimSpace(input.CorrelationID) == "" || strings.TrimSpace(input.RequestID) == "" || input.Now.IsZero() {
		return ErrInvalidInput
	}
	now := input.Now.UTC()
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Queries().MarkPreviewLeaseCreateOperationUncertainV1(ctx, dbsqlc.MarkPreviewLeaseCreateOperationUncertainV1Params{
			ErrorCode: sql.NullString{String: input.ErrorCode, Valid: true}, UpdatedAt: now,
			AccountID: input.AccountID, ResourceID: input.PreviewID,
		}); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return translate(err)
		}
		return insertPreviewLeaseAudit(ctx, tx.Queries(), previewLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.unconfirmed", ChangeType: "dispatch", Outcome: "uncertain", ResourceID: input.PreviewID,
			IdempotencyKey: "tunnel.unconfirmed:" + input.PreviewID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"error_code": input.ErrorCode}, CreatedAt: now,
		})
	})
}

func (s *Store) ReconcilePreviewLeasesV1(ctx context.Context, input ReconcilePreviewLeasesV1Input) (ReconcilePreviewLeasesV1Result, error) {
	if strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) || strings.TrimSpace(input.CorrelationID) == "" || strings.TrimSpace(input.RequestID) == "" || input.OwnerGrace <= 0 || input.Now.IsZero() || input.Limit < 1 || input.Limit > 500 {
		return ReconcilePreviewLeasesV1Result{}, ErrInvalidInput
	}
	if input.BackgroundOwnerGrace < input.OwnerGrace {
		input.BackgroundOwnerGrace = input.OwnerGrace
	}
	now := input.Now.UTC()
	var result ReconcilePreviewLeasesV1Result
	// Read committed: both batch queries claim their leases FOR UPDATE SKIP LOCKED (a lease being renewed or stopped is
	// left for the next pass, and a claimed one is re-checked against its newest version), so concurrent passes and
	// writers never abort each other.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = ReconcilePreviewLeasesV1Result{}
		q := tx.Queries()
		expiredIDs, err := q.ExpirePreviewLeasesV1(ctx, dbsqlc.ExpirePreviewLeasesV1Params{Now: sql.NullTime{Time: now, Valid: true}, OwnerCutoff: now.Add(-input.OwnerGrace), RowLimit: input.Limit})
		if err != nil {
			return translate(err)
		}
		result.HasMore = len(expiredIDs) == int(input.Limit)
		for _, id := range expiredIDs {
			lease, err := q.GetPreviewLeaseForReconciliationV1(ctx, id)
			if err != nil {
				return translate(err)
			}
			record := previewLeaseRecordFromRow(lease)
			if _, err := q.WithdrawPreviewDomainsV1(ctx, dbsqlc.WithdrawPreviewDomainsV1Params{
				QuarantineUntil: sql.NullTime{Time: now.Add(DomainQuarantine), Valid: true}, Now: sql.NullTime{Time: now, Valid: true},
				PreviewID: record.ID, AccountID: record.AccountID, TerminalPreviewGeneration: record.Generation,
			}); err != nil {
				return translate(err)
			}
			if _, err := tunnelcert.RevokePreviewCertificatesTx(ctx, tx, record.AccountID, record.ID, now); err != nil {
				return translate(err)
			}
			result.Expired = append(result.Expired, record)
			if err := insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
				ID: previewLeaseAuditID("tunnel.expired", record.ID, input.RequestID, input.CorrelationID), AccountID: record.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.expired", ChangeType: "expire", Outcome: "changed", ResourceID: record.ID,
				IdempotencyKey: "tunnel.expired:" + record.ID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				Metadata: map[string]any{"endpoint_released": true}, CreatedAt: now,
			}); err != nil {
				return err
			}
			// The lease just went terminal with its create operation still open
			// (the host never reported ready): fail it in the same transaction
			// so it never stays running past the lease.
			if err := failPreviewLeaseCreateOperation(ctx, q, record.AccountID, record.ID, "preview_lease_expired", now); err != nil {
				return err
			}
		}
		ownerLostIDs, err := q.MarkLostPreviewLeasesV1(ctx, dbsqlc.MarkLostPreviewLeasesV1Params{
			Now: sql.NullTime{Time: now, Valid: true}, OwnerCutoff: now.Add(-input.OwnerGrace), BackgroundOwnerCutoff: now.Add(-input.BackgroundOwnerGrace), RowLimit: input.Limit,
		})
		if err != nil {
			return translate(err)
		}
		result.HasMore = result.HasMore || len(ownerLostIDs) == int(input.Limit)
		for _, id := range ownerLostIDs {
			lease, err := q.GetPreviewLeaseForReconciliationV1(ctx, id)
			if err != nil {
				return translate(err)
			}
			record := previewLeaseRecordFromRow(lease)
			if _, err := q.WithdrawPreviewDomainsV1(ctx, dbsqlc.WithdrawPreviewDomainsV1Params{
				QuarantineUntil: sql.NullTime{Time: now.Add(DomainQuarantine), Valid: true}, Now: sql.NullTime{Time: now, Valid: true},
				PreviewID: record.ID, AccountID: record.AccountID, TerminalPreviewGeneration: record.Generation,
			}); err != nil {
				return translate(err)
			}
			if _, err := tunnelcert.RevokePreviewCertificatesTx(ctx, tx, record.AccountID, record.ID, now); err != nil {
				return translate(err)
			}
			result.OwnerLost = append(result.OwnerLost, record)
			if err := insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
				ID: previewLeaseAuditID("tunnel.owner_lost", record.ID, input.RequestID, input.CorrelationID), AccountID: record.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.owner_lost", ChangeType: "expire", Outcome: "changed", ResourceID: record.ID,
				IdempotencyKey: "tunnel.owner_lost:" + record.ID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				Metadata: map[string]any{"endpoint_released": true, "owner_grace_seconds": int(input.OwnerGrace / time.Second)}, CreatedAt: now,
			}); err != nil {
				return err
			}
			// Same as expiry: a lost owner ends the lease, so its still-open
			// create operation ends here too.
			if err := failPreviewLeaseCreateOperation(ctx, q, record.AccountID, record.ID, "preview_owner_lost", now); err != nil {
				return err
			}
		}
		// Leases that went terminal on an earlier tick (or whose row is already
		// gone: retention hard-delete, owner-machine cascade) still hold their
		// create operation open, and retention never deletes an unfinished
		// operation. Fail the bounded oldest batch each tick, so one pass
		// settles at most input.Limit rows and a re-run reads ~0.
		if _, err := tx.Exec(ctx, `UPDATE paperboat.operations o SET state='failed',phase='failed',progress=100,
 retrying=false,next_retry_at=NULL,error_code='preview_lease_gone',outcome='unchanged',completed_at=$1,updated_at=$1
 WHERE o.id IN (SELECT o2.id FROM paperboat.operations o2
 WHERE o2.state IN ('pending','running','uncertain')
 AND o2.resource_kind='preview_lease' AND o2.operation_type='preview.create' AND o2.resource_id IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM paperboat.preview_leases p WHERE p.id=o2.resource_id AND p.account_id=o2.account_id AND p.terminal_state='active')
 ORDER BY o2.updated_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, now, int(input.Limit)); err != nil {
			return translate(err)
		}
		return nil
	})
	if err == nil {
		err = s.decoratePreviewEndpoints(ctx, result.Expired)
	}
	if err == nil {
		err = s.decoratePreviewEndpoints(ctx, result.OwnerLost)
	}
	return result, err
}

type previewLeaseAuditInput struct {
	ID              string
	AccountID       string
	ActorID         string
	ActorType       string
	EventType       string
	ChangeType      string
	Outcome         string
	ResourceID      string
	IdempotencyKey  string
	RequestID       string
	CorrelationID   string
	SourceMachineID string
	Metadata        map[string]any
	CreatedAt       time.Time
}

func insertPreviewLeaseAudit(ctx context.Context, q *dbsqlc.Queries, input previewLeaseAuditInput) error {
	if input.ID == "" || input.AccountID == "" || input.ActorID == "" || input.EventType == "" || input.ResourceID == "" || input.IdempotencyKey == "" || input.RequestID == "" || input.CorrelationID == "" || !validActorType(input.ActorType) {
		return fmt.Errorf("%w: incomplete preview lease audit event", ErrInvalidInput)
	}
	metadata, err := json.Marshal(input.Metadata)
	if err != nil {
		return err
	}
	metadata, err = canonicalSafeJSON(metadata)
	if err != nil {
		return err
	}
	err = audit.WriteTunnelTx(ctx, q, dbsqlc.InsertPreviewTunnelAuditEventParams{
		ID: input.ID, AccountID: nullString(input.AccountID), ActorID: nullString(input.ActorID),
		ActorUserID: actorUserID(input.ActorType, input.ActorID), ActorType: input.ActorType, EventType: input.EventType,
		ChangeType: input.ChangeType, Outcome: input.Outcome, ResourceType: "preview_lease", ResourceID: input.ResourceID,
		IdempotencyKey: nullString(input.IdempotencyKey), RequestID: nullString(input.RequestID),
		CorrelationID: nullString(input.CorrelationID), SourceMachineID: nullString(input.SourceMachineID),
		Metadata: metadata, CreatedAt: input.CreatedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func previewLeaseRecordFromRow(row dbsqlc.PreviewLease) PreviewLeaseRecord {
	return PreviewLeaseRecord{PreviewLease: row, EdgeMode: EdgeModeManaged}
}

func validateCreatePreviewLeaseV1(input CreatePreviewLeaseV1Input) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "lease_id": input.LeaseID, "audit_event_id": input.AuditEventID,
		"account_id": input.AccountID, "actor_id": input.ActorID, "actor_type": input.ActorType,
		"owner_machine_id": input.OwnerMachineID, "owner_session_id": input.OwnerSessionID,
		"target_scheme": input.TargetScheme, "target_address": input.TargetAddress,
		"endpoint": input.Endpoint, "idempotency_key": input.IdempotencyKey,
		"request_id": input.RequestID, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if !ValidPreviewOwnerSessionKind(input.OwnerSessionKind) || len(input.RequestHash) != 32 || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	if input.AccessMode != "public" && input.AccessMode != "private" && input.AccessMode != "team" {
		return ErrInvalidInput
	}
	if !ValidPreviewTargetV1(input.TargetScheme, input.TargetAddress, input.AccessMode) || !ValidPreviewHostHeaderV1(input.TargetScheme, input.HostHeader.String) || input.HostHeader.Valid != (input.HostHeader.String != "") {
		return ErrInvalidInput
	}
	if !validPreviewEndpoint(input.Endpoint) || input.LeaseDeadline.IsZero() || input.Now.IsZero() || !input.LeaseDeadline.After(input.Now) {
		return ErrInvalidInput
	}
	if input.UserDeadline.Valid && (input.UserDeadline.Time.IsZero() || input.UserDeadline.Time.Before(input.Now) || input.LeaseDeadline.After(input.UserDeadline.Time)) {
		return ErrInvalidInput
	}
	if len(input.Domains) > 8 {
		return ErrInvalidInput
	}
	seenDomains := make(map[string]struct{}, len(input.Domains))
	for _, domain := range input.Domains {
		hostname := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain.Hostname), "."))
		if hostname == "" || strings.ContainsAny(hostname, "\r\n\x00") {
			return ErrInvalidInput
		}
		if _, duplicate := seenDomains[hostname]; duplicate {
			return ErrInvalidInput
		}
		seenDomains[hostname] = struct{}{}
	}
	return nil
}

func validateRenewPreviewLeaseV1(input RenewPreviewLeaseV1Input) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "audit_event_id": input.AuditEventID, "account_id": input.AccountID,
		"actor_id": input.ActorID, "actor_type": input.ActorType, "preview_id": input.PreviewID,
		"owner_machine_id": input.OwnerMachineID, "owner_session_id": input.OwnerSessionID,
		"idempotency_key": input.IdempotencyKey, "request_id": input.RequestID, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.ExpectedGeneration < 1 || len(input.RequestHash) != 32 || input.LeaseDeadline.IsZero() || input.Now.IsZero() || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	return nil
}

func validateStopPreviewLeaseV1(input StopPreviewLeaseV1Input) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "audit_event_id": input.AuditEventID, "account_id": input.AccountID, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "preview_id": input.PreviewID, "owner_machine_id": input.OwnerMachineID,
		"owner_session_id": input.OwnerSessionID, "request_id": input.RequestID, "correlation_id": input.CorrelationID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.ExpectedGeneration < 1 || len(input.RequestHash) != 32 || input.Now.IsZero() || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	return nil
}

func validateMarkPreviewLeaseReadyV1(input MarkPreviewLeaseReadyV1Input) error {
	for name, value := range map[string]string{
		"audit_event_id": input.AuditEventID, "account_id": input.AccountID, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "preview_id": input.PreviewID, "request_id": input.RequestID, "correlation_id": input.CorrelationID,
		"allocation_state": input.AllocationState, "edge_state": input.EdgeState, "origin_state": input.OriginState,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.ExpectedGeneration < 1 || input.Now.IsZero() || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	if input.AllocationState != "pending" && input.AllocationState != "ready" && input.AllocationState != "failed" && input.AllocationState != "released" {
		return ErrInvalidInput
	}
	if input.EdgeState != "pending" && input.EdgeState != "ready" && input.EdgeState != "degraded" && input.EdgeState != "down" {
		return ErrInvalidInput
	}
	if input.OriginState != "unknown" && input.OriginState != "ready" && input.OriginState != "degraded" && input.OriginState != "down" {
		return ErrInvalidInput
	}
	return nil
}

func validPreviewEndpoint(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Path != "" || parsed.RawPath != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" || parsed.Port() != "" {
		return false
	}
	host := parsed.Hostname()
	labels := strings.Split(host, ".")
	if len(labels) < 2 || strings.HasPrefix(labels[0], "preview-") {
		return false
	}
	for _, label := range labels {
		if !validPreviewDNSLabel(label) {
			return false
		}
	}
	return true
}

func validPreviewDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// ValidPreviewTargetV1 accepts only local origins. HTTP-family targets are
// loopback host:port values, Unix targets are absolute socket paths, file
// targets are one Inbox file id on the owner machine, and raw
// TCP is deliberately private-only and may address only loopback or RFC1918/
// RFC4193 IP space. The server never turns a public preview into an arbitrary
// network proxy.
func ValidPreviewTargetV1(scheme, raw, accessMode string) bool {
	if strings.TrimSpace(scheme) != scheme || strings.TrimSpace(accessMode) != accessMode {
		return false
	}
	switch scheme {
	case "http", "https", "h2c":
		return validPreviewHostPort(raw, false)
	case "unix":
		return validPreviewUnixPath(raw)
	case "tcp":
		return accessMode == "private" && validPreviewHostPort(raw, true)
	case "file":
		return ValidInboxFileID(raw)
	default:
		return false
	}
}

// ValidPreviewHostHeaderV1 accepts no Host header, or a bare host name on an http, https or h2c target (the
// only schemes with an HTTP request to rewrite).
func ValidPreviewHostHeaderV1(scheme, hostHeader string) bool {
	if hostHeader == "" {
		return true
	}
	switch scheme {
	case "http", "https", "h2c":
		return connectorprotocol.ValidOriginHostName(hostHeader)
	}
	return false
}

// ValidInboxFileID is the shape of a machine's Inbox file id (16 lowercase hex), the address of a
// "file" preview: the machine serves that one Inbox file and resolves the id itself, so the server
// never names a path on it.
func ValidInboxFileID(raw string) bool {
	if len(raw) != 16 {
		return false
	}
	for _, r := range raw {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func validPreviewHostPort(raw string, allowPrivate bool) bool {
	if len(raw) == 0 || len(raw) > 512 || strings.ContainsAny(raw, "\r\n") {
		return false
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host == "" || port == "" {
		return false
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		return false
	}
	return ip.IsLoopback() || allowPrivate && ip.IsPrivate()
}

func validPreviewUnixPath(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	return path.IsAbs(raw) && path.Clean(raw) == raw
}

func completePreviewLeaseCreateOperation(ctx context.Context, q *dbsqlc.Queries, accountID, previewID string, now time.Time) error {
	operation, err := q.GetPreviewLeaseCreateOperationV1(ctx, dbsqlc.GetPreviewLeaseCreateOperationV1Params{AccountID: accountID, ResourceID: sql.NullString{String: previewID, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return translate(err)
	}
	if operation.State != "pending" && operation.State != "running" {
		return nil
	}
	_, err = q.CompletePreviewLeaseCreateOperationV1(ctx, dbsqlc.CompletePreviewLeaseCreateOperationV1Params{
		UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID, AccountID: accountID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func failPreviewLeaseCreateOperation(ctx context.Context, q *dbsqlc.Queries, accountID, previewID, code string, now time.Time) error {
	operation, err := q.GetPreviewLeaseCreateOperationV1(ctx, dbsqlc.GetPreviewLeaseCreateOperationV1Params{AccountID: accountID, ResourceID: sql.NullString{String: previewID, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return translate(err)
	}
	if operation.State != "pending" && operation.State != "running" {
		return nil
	}
	_, err = q.FailPreviewLeaseCreateOperationV1(ctx, dbsqlc.FailPreviewLeaseCreateOperationV1Params{
		ErrorCode: sql.NullString{String: code, Valid: true}, UpdatedAt: now,
		CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID, AccountID: accountID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func translatePreviewLeaseCreateError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && (pgErr.ConstraintName == "preview_leases_endpoint_key" || pgErr.ConstraintName == "preview_leases_endpoint_reserved" || pgErr.ConstraintName == "managed_hostname_reserved") {
		return ErrEndpointConflict
	}
	return translate(err)
}

func previewLeaseAuditID(eventType, resourceID, requestID, correlationID string) string {
	digest := sha256.Sum256([]byte(eventType + "\x00" + resourceID + "\x00" + requestID + "\x00" + correlationID))
	return "aud_preview_" + fmt.Sprintf("%x", digest[:16])
}

func ValidPreviewOwnerSessionKind(kind string) bool {
	return kind == "local_lease" || kind == "foreground" || kind == "lazy_runtime"
}

// PreviewAccessFacts reports, of the previews, the public ones whose browser page loads must sign in on the Free plan (the
// same test the edge snapshot uses), and how many people and email domains the list of each limited one lets in.
func (s *Store) PreviewAccessFacts(ctx context.Context, ids []string) (gated map[string]bool, viewers map[string]int, err error) {
	gated, viewers = map[string]bool{}, map[string]int{}
	if len(ids) == 0 {
		return gated, viewers, nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT p.id,-1 FROM paperboat.preview_leases p
 WHERE p.id=ANY($1::text[]) AND p.access_mode='public' AND paperboat.workspace_navigation_gated('preview',p.id,p.account_id,p.owner_team_id)
UNION ALL
SELECT v.resource_id,CASE v.audience WHEN 'owner' THEN 0 WHEN 'specific_emails' THEN cardinality(v.allowed_emails) ELSE 1 END
FROM paperboat.browser_viewer_policies v WHERE v.resource_kind='preview' AND v.resource_id=ANY($1::text[]) AND v.audience<>'public'`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, nil, err
		}
		if count < 0 {
			gated[id] = true
		} else {
			viewers[id] = count
		}
	}
	return gated, viewers, rows.Err()
}

// AttachedTeams lists the teams the owner attached this preview to.
func (s *Store) AttachedTeams(ctx context.Context, owner, previewID string) ([]string, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT b.team_id FROM paperboat.team_resource_bindings b JOIN paperboat.teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 WHERE b.resource_kind='preview' AND b.resource_id=$2 AND b.owner_account=$1 AND b.active ORDER BY b.team_id`, owner, previewID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CurrentPreviewRoutes exposes only the active carrier route owned by each preview (preview id -> its account),
// in one query for a page; previews without one are absent.
func (s *Store) CurrentPreviewRoutes(ctx context.Context, previews map[string]string) (map[string]string, error) {
	ids, accounts := make([]string, 0, len(previews)), make([]string, 0, len(previews))
	for previewID, accountID := range previews {
		ids, accounts = append(ids, previewID), append(accounts, accountID)
	}
	out := make(map[string]string, len(previews))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT DISTINCT ON (r.preview_id) r.preview_id,r.route_id
 FROM unnest($1::text[],$2::text[]) AS w(preview_id,account_id)
 JOIN paperboat.preview_routes r ON r.preview_id=w.preview_id AND r.account_id=w.account_id AND r.expires_at>now()
 ORDER BY r.preview_id,r.route_generation DESC,r.route_id`, ids, accounts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var previewID, route string
		if err := rows.Scan(&previewID, &route); err != nil {
			return nil, err
		}
		out[previewID] = route
	}
	return out, rows.Err()
}

// decoratePreviewEndpoints marks a managed preview's route pending until every live managed edge serves it. A
// managed name resolves through the platform wildcard to all of them and edges do not forward, so a visitor may land
// on any live edge: the URL is "connecting" until each one holds the route. A drained or dead edge is not live and
// is not waited for. A customer's own (self-hosted) edge never serves a managed preview and is not waited for either:
// only edges eligible for the workspace count (paperboat.node_workspace_edge_eligible).
func (s *Store) decoratePreviewEndpoints(ctx context.Context, records []PreviewLeaseRecord) error {
	if len(records) == 0 {
		return nil
	}
	ids := make([]string, len(records))
	indices := make(map[string]int, len(records))
	for i, record := range records {
		ids[i] = record.ID
		indices[record.ID] = i
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT p.id,paperboat.workspace_edge_mode(p.account_id,p.owner_team_id),CASE WHEN paperboat.workspace_edge_mode(p.account_id,p.owner_team_id)='self-hosted-only' THEN coalesce((SELECT 'https://'||d.hostname FROM paperboat.preview_domains d WHERE d.preview_id=p.id AND d.account_id=p.account_id AND d.deleted_at IS NULL AND d.match_type='exact' AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.certificate_state='ready' AND d.certificate_reference IS NOT NULL AND d.preview_generation=p.generation ORDER BY d.hostname LIMIT 1),'') ELSE NULL END,
 paperboat.preview_managed_route_pending(p.id),coalesce((SELECT h.tunnel_id FROM paperboat.preview_handovers h WHERE h.preview_id=p.id),'')
 FROM paperboat.preview_leases p WHERE p.id=ANY($1::text[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tunnel string
		var endpoint *string
		var mode EdgeMode
		var routePending bool
		if err := rows.Scan(&id, &mode, &endpoint, &routePending, &tunnel); err != nil {
			return err
		}
		records[indices[id]].PublicEndpoint = endpoint
		records[indices[id]].EdgeMode = mode
		records[indices[id]].ManagedRoutePending = routePending
		records[indices[id]].TunnelID = tunnel
	}
	return rows.Err()
}
