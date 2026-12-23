package tunnelstore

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

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

var (
	ErrTunnelLeaseOperationInProgress = errors.New("tunnel lease operation is already in progress")
	ErrTunnelLeaseTerminal            = errors.New("tunnel lease is already terminal")
	ErrTunnelLeaseExpired             = errors.New("tunnel lease deadline has passed")
	ErrTunnelLeaseDeadlineExceeded    = errors.New("tunnel lease deadline exceeds user deadline")
	ErrOwnerNotFound                  = errors.New("tunnel lease owner is not owned by this account")
	ErrEndpointConflict               = errors.New("tunnel lease endpoint conflict")
	ErrSelfhostLeaseDomainRequired    = fmt.Errorf("%w: self-hosted-only tunnel pools cannot serve a Paperboat-managed temporary tunnel URL; configure a custom tunnel domain, or select managed edge mode", ErrInvalidInput)
)

// EdgeMode selects managed or self-hosted publication edges.
type EdgeMode string

const (
	EdgeModeManaged  EdgeMode = "managed-only"
	EdgeModeSelfhost EdgeMode = "self-hosted-only"
)

// TunnelLeaseRecord combines the stable lease row with its lifecycle sidecar.
// Generation is deliberately not exposed by the v1 resource schema, but is
// required for strong HTTP ETags and all lease mutations.
type TunnelLeaseRecord struct {
	dbsqlc.LeasedTunnel
	// PublicEndpoint is a presentation projection; Endpoint remains activation identity.
	PublicEndpoint      *string
	EdgeMode            EdgeMode
	ManagedRoutePending bool
}

type CreateTunnelLeaseV1Input struct {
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
	Domains          []string
}

type CreateTunnelLeaseV1Result struct {
	Lease     TunnelLeaseRecord
	Operation dbsqlc.Operation
	Replayed  bool
}

type RenewTunnelLeaseV1Input struct {
	AccountID      string
	ActorID        string
	TunnelID       string
	OwnerMachineID string
	OwnerSessionID string
	LeaseDeadline  time.Time
	Now            time.Time
}

type RenewTunnelLeaseV1Result struct {
	Lease TunnelLeaseRecord
}

type StopTunnelLeaseV1Input struct {
	ManagementAccountID string
	OperationID         string
	AuditEventID        string
	AccountID           string
	ActorID             string
	ActorType           string
	TunnelID            string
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

type StopTunnelLeaseV1Result struct {
	Lease    TunnelLeaseRecord
	Replayed bool
}

type MarkTunnelLeaseReadyV1Input struct {
	AuditEventID       string
	AccountID          string
	ActorID            string
	ActorType          string
	TunnelID           string
	ExpectedGeneration int64
	AllocationState    string
	EdgeState          string
	OriginState        string
	CorrelationID      string
	RequestID          string
	SourceMachineID    string
	Now                time.Time
}

// MarkTunnelLeaseDispatchUncertainV1Input records that the server could not
// determine whether the host received the one-shot dispatch. The lease stays
// active and pending so a replay can reuse the same operation and lease.
type MarkTunnelLeaseDispatchUncertainV1Input struct {
	AuditEventID    string
	AccountID       string
	ActorID         string
	ActorType       string
	TunnelID        string
	ErrorCode       string
	CorrelationID   string
	RequestID       string
	SourceMachineID string
	Now             time.Time
}

type ReconcileTunnelLeasesV1Input struct {
	ActorID       string
	ActorType     string
	CorrelationID string
	RequestID     string
	Now           time.Time
	OwnerGrace    time.Duration
	// BackgroundOwnerGrace is how long a background temporary tunnel (host-owned, with a user deadline)
	// survives without an owner heartbeat, so a restarting host runtime can resume it.
	BackgroundOwnerGrace time.Duration
	Limit                int32
}

type ReconcileTunnelLeasesV1Result struct {
	Expired   []TunnelLeaseRecord
	OwnerLost []TunnelLeaseRecord
	HasMore   bool
}

var ErrLeasePublicationDenied = errors.New("machine management does not authorize public publication")

// Twin of tunnelv1 verifyHostWithQueries, kept separate: a tunnel host must be online, a tunnel host needs an identity key; the creation transaction locks the machine before evaluating this predicate.
const leaseMachineAuthoritySQL = `SELECT m.user_id<>$1 OR m.owner_team_id IS NOT NULL
 FROM paperboat.user_machines m WHERE m.id=$2 AND (NOT $3::boolean OR (m.state='online' AND m.online))
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 AND m.configured_capabilities @> ARRAY['tunnel_host']::text[]
 AND paperboat.machine_capability_allowed($1,m.id,'tunnel_manage')`

func verifyLeaseMachineAuthority(row interface{ Scan(...any) error }, accessMode string) (bool, error) {
	var shared bool
	if err := row.Scan(&shared); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return false, ErrOwnerNotFound
		}
		return false, err
	}
	if shared && accessMode == "public" {
		return false, ErrLeasePublicationDenied
	}
	return shared, nil
}
func (s *Store) VerifyTunnelLeaseOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return verifyWorkspaceLeaseMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, true)
}

// VerifyTunnelLeaseRenewOwnerV1 is the renewal check for a lease that already exists: the owner machine
// may be offline (asleep) and not yet back online when its first renew after a wake arrives; revoked,
// deleted or unauthorized owners are still refused.
func (s *Store) VerifyTunnelLeaseRenewOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return verifyWorkspaceLeaseMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, false)
}

// ResolveTunnelLeaseMachineAccountV1 proves the enrollment issuer and exact
// target before selecting the independent resource owner. It also permits
// reading/stopping a revoked lease so its machine can clean up.
func (s *Store) ResolveTunnelLeaseMachineAccountV1(ctx context.Context, issuer, machine, leased string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT p.account_id FROM paperboat.leased_tunnels p JOIN paperboat.user_machines m ON m.id=p.owner_machine_id WHERE p.id=$1 AND m.id=$2 AND m.user_id=$3 AND m.deleted_at IS NULL AND (NOT $4 OR paperboat.workspace_tunnel_management_allowed($3,$5,p.id))`, leased, machine, issuer, selected, nullableText(ws.TeamID)).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrOwnerNotFound
	}
	return account, err
}

func (s *Store) ResolveLeaseManagementAccountV1(ctx context.Context, actor, leased string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT account_id FROM paperboat.leased_tunnels WHERE id=$2 AND paperboat.tunnel_management_allowed($1,id) AND (NOT $3 OR paperboat.workspace_tunnel_management_allowed($1,$4,id))`, actor, leased, selected, nullableText(ws.TeamID)).Scan(&account)
	return account, translate(err)
}

// GetTunnelLeaseV1 returns only the account-scoped row. A missing row and a
// row belonging to another account intentionally have the same error.
func (s *Store) GetTunnelLeaseV1(ctx context.Context, accountID, tunnelID string) (TunnelLeaseRecord, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(tunnelID) == "" {
		return TunnelLeaseRecord{}, fmt.Errorf("%w: account and temporary tunnel IDs are required", ErrInvalidInput)
	}
	row, err := s.db.Queries().GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: tunnelID, AccountID: accountID})
	if err != nil {
		return TunnelLeaseRecord{}, translate(err)
	}
	if scope, selected := workspace.FromContext(ctx); selected {
		if row.OwnerTeamID.Valid {
			if row.OwnerTeamID.String != scope.TeamID {
				return TunnelLeaseRecord{}, ErrNotFound
			}
		} else if scope.TeamID != "" {
			var bound bool
			if err := s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='tunnel' AND resource_id=$2 AND owner_account=$3 AND active)`, scope.TeamID, row.ID, row.AccountID).Scan(&bound); err != nil {
				return TunnelLeaseRecord{}, err
			}
			if !bound {
				return TunnelLeaseRecord{}, ErrNotFound
			}
		}
	}
	records := []TunnelLeaseRecord{tunnelLeaseRecordFromRow(row)}
	if err := s.decorateLeaseEndpoints(ctx, records); err != nil {
		return TunnelLeaseRecord{}, err
	}
	return records[0], nil
}

type ListTunnelLeasesV1Input struct {
	AccountID      string
	AfterCreatedAt sql.NullTime
	AfterID        sql.NullString
	Limit          int32
}

// ListTunnelLeasesV1 lists temporary tunnels, ended ones too unless the state filter says otherwise.
func (s *Store) ListTunnelLeasesV1(ctx context.Context, input ListTunnelLeasesV1Input) ([]TunnelLeaseRecord, error) {
	if strings.TrimSpace(input.AccountID) == "" || input.Limit < 1 || input.Limit > 201 {
		return nil, ErrInvalidInput
	}
	if input.AfterCreatedAt.Valid != input.AfterID.Valid {
		return nil, fmt.Errorf("%w: list cursor must contain both timestamp and ID", ErrInvalidInput)
	}
	ws, selected := workspace.FromContext(ctx)
	filters := leaseFilters(ctx)
	rows, err := s.db.Queries().ListTunnelLeasesV1(ctx, dbsqlc.ListTunnelLeasesV1Params{
		AccountID: input.AccountID, AfterCreatedAt: input.AfterCreatedAt, AfterID: input.AfterID, RowLimit: input.Limit, WorkspaceSet: selected, WorkspaceTeamID: nullableText(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	})
	if err != nil {
		return nil, translate(err)
	}
	items := make([]TunnelLeaseRecord, 0, len(rows))
	for _, row := range rows {
		items = append(items, tunnelLeaseRecordFromRow(row))
	}
	if err := s.decorateLeaseEndpoints(ctx, items); err != nil {
		return nil, err
	}
	return items, nil
}

func leaseFilters(ctx context.Context) workspace.InventoryFilters {
	filters := workspace.InventoryFiltersFromContext(ctx)
	if filters.State == "" {
		filters.State = "all"
	}
	return filters
}

// CountTunnelLeasesV1 is how many temporary tunnels ListTunnelLeasesV1 pages through for the account with the request's
// workspace and filters.
func (s *Store) CountTunnelLeasesV1(ctx context.Context, accountID string) (int, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, ErrInvalidInput
	}
	ws, selected := workspace.FromContext(ctx)
	filters := leaseFilters(ctx)
	total, err := s.db.Queries().CountTunnelLeasesV1(ctx, dbsqlc.CountTunnelLeasesV1Params{
		AccountID: accountID, WorkspaceSet: selected, WorkspaceTeamID: nullableText(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	})
	return int(total), translate(err)
}

func (s *Store) CreateTunnelLeaseV1(ctx context.Context, input CreateTunnelLeaseV1Input) (CreateTunnelLeaseV1Result, error) {
	if err := validateCreateTunnelLeaseV1(input); err != nil {
		return CreateTunnelLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	var result CreateTunnelLeaseV1Result
	// The owner machine's write lock, before the transaction: this transaction writes the machine's route assignments,
	// which its runtime attach writes too.
	unlock, lockErr := endpoints.LockMachine(ctx, input.OwnerMachineID)
	if lockErr != nil {
		return CreateTunnelLeaseV1Result{}, lockErr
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
			if err := tx.QueryRow(ctx, `SELECT workspace_publisher_host_capability_allowed($1,$2,$3,'tunnel_manage')`, input.AccountID, nullableText(ws.TeamID), input.OwnerMachineID).Scan(&allowed); err != nil {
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
				return ErrSelfhostLeaseDomainRequired
			}
		}
		if input.OwnerSessionKind == "lazy_runtime" {
			if input.AccessMode == "public" {
				return ErrLeasePublicationDenied
			}
			if _, err := VerifyLazyTunnelLeaseTx(ctx, tx, LazyLeaseAuthority{AccountID: input.AccountID, MachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID, OwnerSessionKind: input.OwnerSessionKind, TargetScheme: input.TargetScheme, TargetAddress: input.TargetAddress, Endpoint: input.Endpoint, ActivationID: input.IdempotencyKey}); err != nil {
				return err
			}
		} else if _, err := verifyLeaseMachineAuthority(tx.QueryRow(ctx, leaseMachineAuthoritySQL, input.AccountID, input.OwnerMachineID, true), input.AccessMode); err != nil {
			return err
		}
		q := tx.Queries()
		operation, replayed, err := BeginOperation(ctx, q, dbsqlc.CreateTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "tunnel.create", ResourceKind: "tunnel",
			Phase: "persisting", State: "running", Progress: 15, Outcome: "unchanged",
			CorrelationID: input.CorrelationID,
		}, false)
		if err == nil && replayed {
			if !operation.ResourceID.Valid {
				return ErrTunnelLeaseOperationInProgress
			}
			lease, getErr := q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: operation.ResourceID.String, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			if selected && lease.OwnerTeamID != nullableText(ws.TeamID) {
				return ErrIdempotencyConflict
			}
			if lease.OwnerSessionKind != input.OwnerSessionKind {
				return ErrIdempotencyConflict
			}
			result = CreateTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(lease), Operation: operation, Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		// A new temporary tunnel past the plan's active tunnels-and-tunnels limit is refused; a replay
		// of an existing one (above) never is.
		if err := planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, planlimits.Publications); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
			return err
		}
		if err := createLeasedTunnelTx(ctx, tx, input, ws.TeamID, now); err != nil {
			return err
		}
		if err := endpoints.RegisterLeaseTx(ctx, tx, endpoints.Lease{TunnelID: input.LeaseID, AccountID: input.AccountID, OwnerTeamID: ws.TeamID, AgentMachineID: input.OwnerMachineID, AccessMode: input.AccessMode, Endpoint: input.Endpoint}); err != nil {
			return err
		}
		if selected && ws.TeamID != "" {
			if err := BindWorkspacePublisherTx(ctx, tx, ws.TeamID, "tunnel", input.LeaseID, input.AccountID); err != nil {
				return err
			}
		}
		lease, err := q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.LeaseID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if len(input.Domains) > 0 {
			if s.leaseDomains == nil {
				return fmt.Errorf("%w: custom domains are unavailable", ErrInvalidInput)
			}
			if err := s.leaseDomains.CreateLeaseDomainsTx(ctx, tx, LeaseDomainsInput{AccountID: input.AccountID, OwnerTeamID: nullableText(ws.TeamID),
				TunnelID: input.LeaseID, RouteID: lease.TunnelRouteID, StableEndpoint: input.Endpoint, Hostnames: input.Domains, Now: now}); err != nil {
				return err
			}
		}
		operation, err = q.CompleteTunnelOperation(ctx, dbsqlc.CompleteTunnelOperationParams{
			ResourceID: sql.NullString{String: input.LeaseID, Valid: true}, Phase: "connecting", State: "running",
			Progress: 60, Outcome: "changed", ResultReference: sql.NullString{String: input.LeaseID, Valid: true},
			UpdatedAt: now, CompletedAt: sql.NullTime{}, ID: operation.ID,
		})
		if err != nil {
			return translate(err)
		}
		if err := insertTunnelLeaseAudit(ctx, q, tunnelLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.created", ChangeType: "create", Outcome: "changed", ResourceID: input.LeaseID,
			IdempotencyKey: input.IdempotencyKey, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{
				"access_mode": input.AccessMode, "allocation_state": "pending", "persistent": false,
			}, CreatedAt: now,
		}); err != nil {
			return err
		}
		result = CreateTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(lease), Operation: operation}
		return nil
	})
	if err == nil {
		records := []TunnelLeaseRecord{result.Lease}
		err = s.decorateLeaseEndpoints(ctx, records)
		result.Lease = records[0]
	}
	return result, err
}

// createLeasedTunnelTx writes the three rows of a temporary tunnel: its lease, the tunnel and the tunnel's one route.
func createLeasedTunnelTx(ctx context.Context, tx *db.Tx, input CreateTunnelLeaseV1Input, team string, now time.Time) error {
	q := tx.Queries()
	if err := q.CreateTunnelLeaseV1(ctx, dbsqlc.CreateTunnelLeaseV1Params{
		TunnelID: input.LeaseID, OwnerMachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID,
		OwnerSessionKind: input.OwnerSessionKind, LeaseDeadline: input.LeaseDeadline, Now: now,
	}); err != nil {
		return translate(err)
	}
	hostname := strings.TrimPrefix(input.Endpoint, "https://")
	// Named after its address; a tunnel somebody already named so keeps the name, and this one goes by its id.
	name, _, _ := strings.Cut(hostname, ".")
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnels WHERE name=$1 AND deleted_at IS NULL AND CASE WHEN $3::text IS NULL THEN account_id=$2 AND owner_team_id IS NULL ELSE owner_team_id=$3 END)`,
		name, input.AccountID, nullableText(team)).Scan(&taken); err != nil {
		return err
	}
	if taken {
		name = input.LeaseID
	}
	if _, err := q.CreateTunnel(ctx, dbsqlc.CreateTunnelParams{
		ID: input.LeaseID, AccountID: input.AccountID, OwnerTeamID: nullableText(team), Name: name, DesiredState: "active", AccessMode: input.AccessMode,
		StableEndpointID: "endpoint_" + uuid.NewString(), StableEndpoint: input.Endpoint, CreatedByHostID: input.OwnerMachineID, CreatedByActorID: input.ActorID,
		ExpiresAt: input.UserDeadline, SummaryCode: "pending", Now: now,
	}); err != nil {
		return translateTunnelLeaseCreateError(err)
	}
	route := dbsqlc.CreateTunnelRouteParams{
		ID: tunnelv1.DefaultRouteID(input.LeaseID), TunnelID: input.LeaseID, Name: "default", Protocol: "http", MatchType: "managed", MatchHostname: nullableText(hostname),
		Priority: 100, OriginScheme: input.TargetScheme, OriginAddress: input.TargetAddress, PreserveHost: !input.HostHeader.Valid, HostOverride: input.HostHeader,
		TlsVerification: "not_applicable", ConnectTimeoutMs: 10000, IdleTimeoutMs: 90000, DesiredState: "active",
		CreatedByActorID: input.ActorID, UpdatedByActorID: input.ActorID, Now: now,
	}
	switch input.TargetScheme {
	case "https":
		route.TlsVerification = "system"
	case "tcp": // private only (ValidLeaseTargetV1)
		route.Protocol, route.MatchType, route.MatchHostname, route.PreserveHost = "private_tcp", "catch_all", sql.NullString{}, false
	}
	_, err := q.CreateTunnelRoute(ctx, route)
	return translateTunnelLeaseCreateError(err)
}

func (s *Store) RenewTunnelLeaseV1(ctx context.Context, input RenewTunnelLeaseV1Input) (RenewTunnelLeaseV1Result, error) {
	if err := validateRenewTunnelLeaseV1(input); err != nil {
		return RenewTunnelLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	if !input.LeaseDeadline.After(now) {
		return RenewTunnelLeaseV1Result{}, ErrTunnelLeaseExpired
	}
	var lease dbsqlc.LeasedTunnel
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, selected := workspace.FromContext(ctx); selected {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			if err := s.authorizeWorkspaceLeaseTx(ctx, tx, input.ActorID, input.TunnelID); err != nil {
				return err
			}
		}
		q := tx.Queries()
		renewed, err := q.RenewTunnelLeaseV1(ctx, dbsqlc.RenewTunnelLeaseV1Params{
			LeaseDeadline: input.LeaseDeadline, Now: now, ID: input.TunnelID, OwnerMachineID: input.OwnerMachineID, OwnerSessionID: input.OwnerSessionID,
		})
		if err != nil {
			return translate(err)
		}
		if lease, err = q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.TunnelID, AccountID: input.AccountID}); err != nil {
			return translate(err)
		}
		switch {
		case lease.UserDeadline.Valid && input.LeaseDeadline.After(lease.UserDeadline.Time):
			return ErrTunnelLeaseDeadlineExceeded
		case renewed == 1:
			return nil
		case lease.TerminalState != "active":
			return ErrTunnelLeaseTerminal
		default: // another owner's session
			return ErrGenerationConflict
		}
	})
	if err != nil {
		return RenewTunnelLeaseV1Result{}, err
	}
	records := []TunnelLeaseRecord{tunnelLeaseRecordFromRow(lease)}
	err = s.decorateLeaseEndpoints(ctx, records)
	return RenewTunnelLeaseV1Result{Lease: records[0]}, err
}

// endLeaseTx ends a temporary tunnel and gives its domains and certificates up. It reports false when the lease had ended
// already or the tunnel was made lasting.
func endLeaseTx(ctx context.Context, tx *db.Tx, id, reason string, now time.Time) (dbsqlc.LeasedTunnel, bool, error) {
	ended, err := endpoints.EndLeasesTx(ctx, tx, []string{id}, reason, now)
	if err != nil || ended == 0 {
		return dbsqlc.LeasedTunnel{}, false, translate(err)
	}
	var lease dbsqlc.LeasedTunnel
	var account string
	if err := tx.QueryRow(ctx, `SELECT account_id FROM tunnels WHERE id=$1`, id).Scan(&account); err != nil {
		return lease, false, translate(err)
	}
	if lease, err = tx.Queries().GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: id, AccountID: account}); err != nil {
		return lease, false, translate(err)
	}
	return lease, true, nil
}

func (s *Store) StopTunnelLeaseV1(ctx context.Context, input StopTunnelLeaseV1Input) (StopTunnelLeaseV1Result, error) {
	if err := validateStopTunnelLeaseV1(input); err != nil {
		return StopTunnelLeaseV1Result{}, err
	}
	now := input.Now.UTC()
	var result StopTunnelLeaseV1Result
	// Read committed: the lease row is locked before its generation is checked, and the operation key is unique.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = StopTunnelLeaseV1Result{}
		if _, selected := workspace.FromContext(ctx); selected {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			actor := input.ManagementAccountID
			if actor == "" {
				actor = input.ActorID
			}
			if err := s.authorizeWorkspaceLeaseTx(ctx, tx, actor, input.TunnelID); err != nil {
				return err
			}
		}
		if input.ManagementAccountID != "" {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			var allowed bool
			ws, selected := workspace.FromContext(ctx)
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM leased_tunnels WHERE id=$1 AND account_id=$2 AND tunnel_management_allowed($3,id) AND (NOT $4 OR workspace_tunnel_management_allowed($3,$5,id)))`, input.TunnelID, input.AccountID, input.ManagementAccountID, selected, nullableText(ws.TeamID)).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return ErrNotFound
			}
		}
		q := tx.Queries()
		operation, replayed, err := BeginOperation(ctx, q, dbsqlc.CreateTunnelOperationParams{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "tunnel.stop", ResourceKind: "tunnel",
			ResourceID: sql.NullString{String: input.TunnelID, Valid: true}, Phase: "persisting", State: "running",
			Progress: 50, Outcome: "unchanged", CorrelationID: input.CorrelationID,
		}, true)
		if err == nil && replayed {
			current, getErr := q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.TunnelID, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			result = StopTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(current), Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		if _, err := q.LockTunnelLeaseV1(ctx, input.TunnelID); err != nil {
			return translate(err)
		}
		current, err := q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.TunnelID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.TerminalState != "active" {
			operation, err = q.CompleteTunnelOperation(ctx, dbsqlc.CompleteTunnelOperationParams{
				ResourceID: sql.NullString{String: input.TunnelID, Valid: true}, Phase: "ready", State: "succeeded",
				Progress: 100, Outcome: "unchanged", ResultReference: sql.NullString{String: input.TunnelID, Valid: true},
				UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID,
			})
			if err != nil {
				return translate(err)
			}
			result = StopTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(current), Replayed: true}
			return nil
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		if current.OwnerMachineID != input.OwnerMachineID || current.OwnerSessionID != input.OwnerSessionID {
			return ErrGenerationConflict
		}
		reason := "stopped"
		if !current.LeaseDeadline.After(now) {
			reason = "expired"
		}
		stopped, ended, err := endLeaseTx(ctx, tx, input.TunnelID, reason, now)
		if err != nil {
			return err
		}
		if !ended { // made lasting: stopping that is the tunnel's own delete
			return ErrTunnelLeaseTerminal
		}
		key := input.IdempotencyKey
		if key == "" {
			key = "tunnel.stop:" + input.TunnelID
		}
		if err := insertTunnelLeaseAudit(ctx, q, tunnelLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.stopped", ChangeType: "stop", Outcome: "changed", ResourceID: input.TunnelID,
			IdempotencyKey: key, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"endpoint_released": true}, CreatedAt: now,
		}); err != nil {
			return err
		}
		if _, err = q.CompleteTunnelOperation(ctx, dbsqlc.CompleteTunnelOperationParams{
			ResourceID: sql.NullString{String: input.TunnelID, Valid: true}, Phase: "ready", State: "succeeded",
			Progress: 100, Outcome: "changed", ResultReference: sql.NullString{String: input.TunnelID, Valid: true},
			UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID,
		}); err != nil {
			return translate(err)
		}
		result = StopTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(stopped)}
		return nil
	})
	if err == nil {
		records := []TunnelLeaseRecord{result.Lease}
		err = s.decorateLeaseEndpoints(ctx, records)
		result.Lease = records[0]
	}
	return result, err
}

func (s *Store) MarkTunnelLeaseReadyV1(ctx context.Context, input MarkTunnelLeaseReadyV1Input) (TunnelLeaseRecord, error) {
	if err := validateMarkTunnelLeaseReadyV1(input); err != nil {
		return TunnelLeaseRecord{}, err
	}
	now := input.Now.UTC()
	var result TunnelLeaseRecord
	// Read committed: ObserveTunnelLeaseV1 checks the expected generation on the newest version of the tunnel row.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = TunnelLeaseRecord{}
		q := tx.Queries()
		current, err := q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.TunnelID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.TerminalState != "active" {
			result = tunnelLeaseRecordFromRow(current)
			return nil
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		var updated dbsqlc.LeasedTunnel
		if input.AllocationState == "failed" {
			var ended bool
			if updated, ended, err = endLeaseTx(ctx, tx, input.TunnelID, "failed", now); err != nil {
				return err
			}
			if !ended {
				return ErrGenerationConflict
			}
		} else {
			observed, err := q.ObserveTunnelLeaseV1(ctx, dbsqlc.ObserveTunnelLeaseV1Params{
				AllocationState: input.AllocationState, EdgeState: input.EdgeState, OriginState: input.OriginState,
				Now: now, ID: input.TunnelID, ExpectedGeneration: input.ExpectedGeneration,
			})
			if err != nil {
				return translate(err)
			}
			if !observed {
				return ErrGenerationConflict
			}
			if updated, err = q.GetTunnelLeaseV1(ctx, dbsqlc.GetTunnelLeaseV1Params{ID: input.TunnelID, AccountID: input.AccountID}); err != nil {
				return translate(err)
			}
		}
		result = tunnelLeaseRecordFromRow(updated)
		if updated.AllocationState == "failed" {
			if err := failTunnelLeaseCreateOperation(ctx, q, input.AccountID, input.TunnelID, "tunnel_allocation_failed", now); err != nil {
				return err
			}
			return insertTunnelLeaseAudit(ctx, q, tunnelLeaseAuditInput{
				ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.failed", ChangeType: "state", Outcome: "changed", ResourceID: input.TunnelID,
				IdempotencyKey: "tunnel.failed:" + input.TunnelID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"allocation_state": "failed"}, CreatedAt: now,
			})
		}
		if updated.AllocationState == "ready" && updated.EdgeState == "ready" && updated.OriginState == "ready" {
			if err := completeTunnelLeaseCreateOperation(ctx, q, input.AccountID, input.TunnelID, now); err != nil {
				return err
			}
			return insertTunnelLeaseAudit(ctx, q, tunnelLeaseAuditInput{
				ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "tunnel.ready", ChangeType: "state", Outcome: "changed", ResourceID: input.TunnelID,
				IdempotencyKey: "tunnel.ready:" + input.TunnelID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"allocation_state": "ready", "edge_state": "ready", "origin_state": "ready"}, CreatedAt: now,
			})
		}
		return nil
	})
	if err == nil {
		records := []TunnelLeaseRecord{result}
		err = s.decorateLeaseEndpoints(ctx, records)
		result = records[0]
	}
	return result, err
}

// MarkTunnelLeaseDispatchUncertainV1 is deliberately separate from
// readiness. A transport timeout is not evidence of edge/origin readiness and
// must never advance the lease generation or complete the create operation.
func (s *Store) MarkTunnelLeaseDispatchUncertainV1(ctx context.Context, input MarkTunnelLeaseDispatchUncertainV1Input) error {
	if strings.TrimSpace(input.AuditEventID) == "" || strings.TrimSpace(input.AccountID) == "" || strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) || strings.TrimSpace(input.TunnelID) == "" || strings.TrimSpace(input.ErrorCode) == "" || strings.TrimSpace(input.CorrelationID) == "" || strings.TrimSpace(input.RequestID) == "" || input.Now.IsZero() {
		return ErrInvalidInput
	}
	now := input.Now.UTC()
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Queries().MarkTunnelLeaseCreateOperationUncertainV1(ctx, dbsqlc.MarkTunnelLeaseCreateOperationUncertainV1Params{
			ErrorCode: sql.NullString{String: input.ErrorCode, Valid: true}, UpdatedAt: now,
			AccountID: input.AccountID, ResourceID: sql.NullString{String: input.TunnelID, Valid: true},
		}); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return translate(err)
		}
		return insertTunnelLeaseAudit(ctx, tx.Queries(), tunnelLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.dispatch_uncertain", ChangeType: "dispatch", Outcome: "uncertain", ResourceID: input.TunnelID,
			IdempotencyKey: "tunnel.dispatch_uncertain:" + input.TunnelID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"error_code": input.ErrorCode}, CreatedAt: now,
		})
	})
}

func (s *Store) ReconcileTunnelLeasesV1(ctx context.Context, input ReconcileTunnelLeasesV1Input) (ReconcileTunnelLeasesV1Result, error) {
	if strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) || strings.TrimSpace(input.CorrelationID) == "" || strings.TrimSpace(input.RequestID) == "" || input.OwnerGrace <= 0 || input.Now.IsZero() || input.Limit < 1 || input.Limit > 500 {
		return ReconcileTunnelLeasesV1Result{}, ErrInvalidInput
	}
	if input.BackgroundOwnerGrace < input.OwnerGrace {
		input.BackgroundOwnerGrace = input.OwnerGrace
	}
	now := input.Now.UTC()
	var result ReconcileTunnelLeasesV1Result
	// Read committed: both batch queries claim their leases FOR UPDATE SKIP LOCKED (a lease being renewed or stopped is
	// left for the next pass, and a claimed one is re-checked against its newest version), so concurrent passes and
	// writers never abort each other.
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		result = ReconcileTunnelLeasesV1Result{}
		q := tx.Queries()
		lapsed, err := q.ListLapsedTunnelLeasesV1(ctx, dbsqlc.ListLapsedTunnelLeasesV1Params{Now: now, OwnerCutoff: now.Add(-input.OwnerGrace), RowLimit: input.Limit})
		if err != nil {
			return translate(err)
		}
		if result.Expired, err = endReconciledLeasesTx(ctx, tx, input, lapsed, "expired", now); err != nil {
			return err
		}
		lost, err := q.ListLostTunnelLeasesV1(ctx, dbsqlc.ListLostTunnelLeasesV1Params{
			Now: now, OwnerCutoff: now.Add(-input.OwnerGrace), BackgroundOwnerCutoff: now.Add(-input.BackgroundOwnerGrace), RowLimit: input.Limit,
		})
		if err != nil {
			return translate(err)
		}
		if result.OwnerLost, err = endReconciledLeasesTx(ctx, tx, input, lost, "owner_lost", now); err != nil {
			return err
		}
		result.HasMore = len(lapsed) == int(input.Limit) || len(lost) == int(input.Limit)
		// Tunnels that ended on an earlier tick (or whose row is already gone: retention, a removed machine) still hold
		// their create operation open, and retention never deletes an unfinished operation. Fail the bounded oldest batch
		// each tick, so one pass settles at most input.Limit rows and a re-run reads ~0.
		if _, err := tx.Exec(ctx, `UPDATE paperboat.operations o SET state='failed',phase='failed',progress=100,
 retrying=false,next_retry_at=NULL,error_code='tunnel_lease_gone',outcome='unchanged',completed_at=$1,updated_at=$1
 WHERE o.id IN (SELECT o2.id FROM paperboat.operations o2
 WHERE o2.state IN ('pending','running','uncertain')
 AND o2.resource_kind='tunnel' AND o2.operation_type='tunnel.create' AND o2.resource_id IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id=o2.resource_id AND t.account_id=o2.account_id AND t.deleted_at IS NULL)
 ORDER BY o2.updated_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, now, int(input.Limit)); err != nil {
			return translate(err)
		}
		return nil
	})
	if err == nil {
		err = s.decorateLeaseEndpoints(ctx, result.Expired)
	}
	if err == nil {
		err = s.decorateLeaseEndpoints(ctx, result.OwnerLost)
	}
	return result, err
}

// endReconciledLeasesTx ends the listed leases, which the caller holds locked, for the worker.
func endReconciledLeasesTx(ctx context.Context, tx *db.Tx, input ReconcileTunnelLeasesV1Input, ids []string, reason string, now time.Time) ([]TunnelLeaseRecord, error) {
	event, code := "tunnel."+reason, "tunnel_"+reason
	records := make([]TunnelLeaseRecord, 0, len(ids))
	for _, id := range ids {
		lease, ended, err := endLeaseTx(ctx, tx, id, reason, now)
		if err != nil {
			return nil, err
		}
		if !ended {
			continue
		}
		records = append(records, tunnelLeaseRecordFromRow(lease))
		metadata := map[string]any{"endpoint_released": true}
		if reason == "owner_lost" {
			metadata["owner_grace_seconds"] = int(input.OwnerGrace / time.Second)
		}
		if err := insertTunnelLeaseAudit(ctx, tx.Queries(), tunnelLeaseAuditInput{
			ID: tunnelLeaseAuditID(event, id, input.RequestID, input.CorrelationID), AccountID: lease.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: event, ChangeType: "expire", Outcome: "changed", ResourceID: id,
			IdempotencyKey: event + ":" + id, RequestID: input.RequestID, CorrelationID: input.CorrelationID, Metadata: metadata, CreatedAt: now,
		}); err != nil {
			return nil, err
		}
		// The host never reported ready: the create operation ends with the tunnel.
		if err := failTunnelLeaseCreateOperation(ctx, tx.Queries(), lease.AccountID, id, code, now); err != nil {
			return nil, err
		}
	}
	return records, nil
}

type tunnelLeaseAuditInput struct {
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

func insertTunnelLeaseAudit(ctx context.Context, q *dbsqlc.Queries, input tunnelLeaseAuditInput) error {
	if input.ID == "" || input.AccountID == "" || input.ActorID == "" || input.EventType == "" || input.ResourceID == "" || input.IdempotencyKey == "" || input.RequestID == "" || input.CorrelationID == "" || !validActorType(input.ActorType) {
		return fmt.Errorf("%w: incomplete tunnel lease audit event", ErrInvalidInput)
	}
	metadata, err := json.Marshal(input.Metadata)
	if err != nil {
		return err
	}
	metadata, err = canonicalSafeJSON(metadata)
	if err != nil {
		return err
	}
	_, err = q.InsertTunnelAuditEvent(ctx, dbsqlc.InsertTunnelAuditEventParams{
		ID: input.ID, AccountID: nullString(input.AccountID), ActorID: nullString(input.ActorID),
		ActorUserID: actorUserID(input.ActorType, input.ActorID), ActorType: input.ActorType, EventType: input.EventType,
		ChangeType: input.ChangeType, Outcome: input.Outcome, ResourceType: "tunnel", ResourceID: input.ResourceID,
		IdempotencyKey: nullString(input.IdempotencyKey), RequestID: nullString(input.RequestID),
		CorrelationID: nullString(input.CorrelationID), SourceMachineID: nullString(input.SourceMachineID),
		Metadata: metadata, CreatedAt: input.CreatedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func tunnelLeaseRecordFromRow(row dbsqlc.LeasedTunnel) TunnelLeaseRecord {
	return TunnelLeaseRecord{LeasedTunnel: row, EdgeMode: EdgeModeManaged}
}

func validateCreateTunnelLeaseV1(input CreateTunnelLeaseV1Input) error {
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
	if !ValidLeaseOwnerSessionKind(input.OwnerSessionKind) || len(input.RequestHash) != 32 || !validActorType(input.ActorType) {
		return ErrInvalidInput
	}
	if input.AccessMode != "public" && input.AccessMode != "private" && input.AccessMode != "team" {
		return ErrInvalidInput
	}
	if !ValidLeaseTargetV1(input.TargetScheme, input.TargetAddress, input.AccessMode) || !ValidLeaseHostHeaderV1(input.TargetScheme, input.HostHeader.String) || input.HostHeader.Valid != (input.HostHeader.String != "") {
		return ErrInvalidInput
	}
	if !validLeaseEndpoint(input.Endpoint) || input.LeaseDeadline.IsZero() || input.Now.IsZero() || !input.LeaseDeadline.After(input.Now) {
		return ErrInvalidInput
	}
	if input.UserDeadline.Valid && (input.UserDeadline.Time.IsZero() || input.UserDeadline.Time.Before(input.Now) || input.LeaseDeadline.After(input.UserDeadline.Time)) {
		return ErrInvalidInput
	}
	return nil
}

func validateRenewTunnelLeaseV1(input RenewTunnelLeaseV1Input) error {
	for name, value := range map[string]string{
		"account_id": input.AccountID, "actor_id": input.ActorID, "tunnel_id": input.TunnelID,
		"owner_machine_id": input.OwnerMachineID, "owner_session_id": input.OwnerSessionID,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
	}
	if input.LeaseDeadline.IsZero() || input.Now.IsZero() {
		return ErrInvalidInput
	}
	return nil
}

func validateStopTunnelLeaseV1(input StopTunnelLeaseV1Input) error {
	for name, value := range map[string]string{
		"operation_id": input.OperationID, "audit_event_id": input.AuditEventID, "account_id": input.AccountID, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "tunnel_id": input.TunnelID, "owner_machine_id": input.OwnerMachineID,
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

func validateMarkTunnelLeaseReadyV1(input MarkTunnelLeaseReadyV1Input) error {
	for name, value := range map[string]string{
		"audit_event_id": input.AuditEventID, "account_id": input.AccountID, "actor_id": input.ActorID,
		"actor_type": input.ActorType, "tunnel_id": input.TunnelID, "request_id": input.RequestID, "correlation_id": input.CorrelationID,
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

func validLeaseEndpoint(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Path != "" || parsed.RawPath != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" || parsed.Port() != "" {
		return false
	}
	host := parsed.Hostname()
	labels := strings.Split(host, ".")
	if len(labels) < 2 || strings.HasPrefix(labels[0], "tunnel-") {
		return false
	}
	for _, label := range labels {
		if !validLeaseDNSLabel(label) {
			return false
		}
	}
	return true
}

func validLeaseDNSLabel(label string) bool {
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

// ValidLeaseTargetV1 accepts only local origins. HTTP-family targets are
// loopback host:port values, Unix targets are absolute socket paths, file
// targets are one Inbox file id on the owner machine, and raw
// TCP is deliberately private-only and may address only loopback or RFC1918/
// RFC4193 IP space. The server never turns a public temporary tunnel into an arbitrary
// network proxy.
func ValidLeaseTargetV1(scheme, raw, accessMode string) bool {
	if strings.TrimSpace(scheme) != scheme || strings.TrimSpace(accessMode) != accessMode {
		return false
	}
	switch scheme {
	case "http", "https", "h2c":
		return validLeaseHostPort(raw, false)
	case "unix":
		return validLeaseUnixPath(raw)
	case "tcp":
		return accessMode == "private" && validLeaseHostPort(raw, true)
	case "file":
		return ValidInboxFileID(raw)
	default:
		return false
	}
}

// ValidLeaseHostHeaderV1 accepts no Host header, or a bare host name on an http, https or h2c target (the
// only schemes with an HTTP request to rewrite).
func ValidLeaseHostHeaderV1(scheme, hostHeader string) bool {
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
// "file" temporary tunnel: the machine serves that one Inbox file and resolves the id itself, so the server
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

func validLeaseHostPort(raw string, allowPrivate bool) bool {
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

func validLeaseUnixPath(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	return path.IsAbs(raw) && path.Clean(raw) == raw
}

func completeTunnelLeaseCreateOperation(ctx context.Context, q *dbsqlc.Queries, accountID, tunnelID string, now time.Time) error {
	operation, err := q.GetTunnelLeaseCreateOperationV1(ctx, dbsqlc.GetTunnelLeaseCreateOperationV1Params{AccountID: accountID, ResourceID: sql.NullString{String: tunnelID, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return translate(err)
	}
	if operation.State != "pending" && operation.State != "running" {
		return nil
	}
	_, err = q.CompleteTunnelLeaseCreateOperationV1(ctx, dbsqlc.CompleteTunnelLeaseCreateOperationV1Params{
		UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID, AccountID: accountID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func failTunnelLeaseCreateOperation(ctx context.Context, q *dbsqlc.Queries, accountID, tunnelID, code string, now time.Time) error {
	operation, err := q.GetTunnelLeaseCreateOperationV1(ctx, dbsqlc.GetTunnelLeaseCreateOperationV1Params{AccountID: accountID, ResourceID: sql.NullString{String: tunnelID, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return translate(err)
	}
	if operation.State != "pending" && operation.State != "running" {
		return nil
	}
	_, err = q.FailTunnelLeaseCreateOperationV1(ctx, dbsqlc.FailTunnelLeaseCreateOperationV1Params{
		ErrorCode: sql.NullString{String: code, Valid: true}, UpdatedAt: now,
		CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operation.ID, AccountID: accountID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return translate(err)
}

func translateTunnelLeaseCreateError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && (pgErr.ConstraintName == "tunnels_live_stable_endpoint" || pgErr.ConstraintName == "managed_hostname_reserved") {
		return ErrEndpointConflict
	}
	return translate(err)
}

func tunnelLeaseAuditID(eventType, resourceID, requestID, correlationID string) string {
	digest := sha256.Sum256([]byte(eventType + "\x00" + resourceID + "\x00" + requestID + "\x00" + correlationID))
	return "aud_tunnel_" + fmt.Sprintf("%x", digest[:16])
}

func ValidLeaseOwnerSessionKind(kind string) bool {
	return kind == "local_lease" || kind == "foreground" || kind == "lazy_runtime"
}

// TunnelTemporary reports whether only a lease keeps this tunnel; false for one that does not exist.
func (s *Store) TunnelTemporary(ctx context.Context, id string) (temporary bool, err error) {
	err = s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_leases WHERE tunnel_id=$1 AND converted_at IS NULL)`, id).Scan(&temporary)
	return temporary, translate(err)
}

// LeaseAccessFacts reports, of the temporary tunnels, the public ones whose browser page loads must sign in on the Free plan (the
// same test the edge snapshot uses), and how many people and email domains the list of each limited one lets in.
func (s *Store) LeaseAccessFacts(ctx context.Context, ids []string) (gated map[string]bool, viewers map[string]int, err error) {
	gated, viewers = map[string]bool{}, map[string]int{}
	if len(ids) == 0 {
		return gated, viewers, nil
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT p.id,-1 FROM paperboat.tunnels p
 WHERE p.id=ANY($1::text[]) AND p.access_mode='public' AND paperboat.workspace_navigation_gated('tunnel',p.id,p.account_id,p.owner_team_id)
UNION ALL
SELECT v.resource_id,CASE v.audience WHEN 'owner' THEN 0 WHEN 'specific_emails' THEN cardinality(v.allowed_emails) ELSE 1 END
FROM paperboat.browser_viewer_policies v WHERE v.resource_kind='tunnel' AND v.resource_id=ANY($1::text[]) AND v.audience<>'public'`, ids)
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

// AttachedTeams lists the teams the owner attached this temporary tunnel to.
func (s *Store) AttachedTeams(ctx context.Context, owner, tunnelID string) ([]string, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT b.team_id FROM paperboat.team_resource_bindings b JOIN paperboat.teams t ON t.team_id=b.team_id AND t.deleted_at IS NULL
 WHERE b.resource_kind='tunnel' AND b.resource_id=$2 AND b.owner_account=$1 AND b.active ORDER BY b.team_id`, owner, tunnelID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// decorateLeaseEndpoints marks a managed temporary tunnel's route pending until every live managed edge serves it. A
// managed name resolves through the platform wildcard to all of them and edges do not forward, so a visitor may land
// on any live edge: the URL is "connecting" until each one holds the route. A drained or dead edge is not live and
// is not waited for. A customer's own (self-hosted) edge never serves a managed tunnel and is not waited for either:
// only edges eligible for the workspace count (paperboat.node_workspace_edge_eligible).
func (s *Store) decorateLeaseEndpoints(ctx context.Context, records []TunnelLeaseRecord) error {
	if len(records) == 0 {
		return nil
	}
	ids := make([]string, len(records))
	indices := make(map[string]int, len(records))
	for i, record := range records {
		ids[i] = record.ID
		indices[record.ID] = i
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT p.id,paperboat.workspace_edge_mode(p.account_id,p.owner_team_id),CASE WHEN paperboat.workspace_edge_mode(p.account_id,p.owner_team_id)='self-hosted-only' THEN coalesce((SELECT 'https://'||d.hostname FROM paperboat.tunnel_domains d WHERE d.tunnel_id=p.id AND d.account_id=p.account_id AND d.deleted_at IS NULL AND d.match_type='exact' AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.certificate_state='ready' AND d.certificate_reference IS NOT NULL ORDER BY d.hostname LIMIT 1),'') ELSE NULL END,
 paperboat.leased_tunnel_pending(p.id)
 FROM paperboat.tunnels p WHERE p.id=ANY($1::text[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var endpoint *string
		var mode EdgeMode
		var routePending bool
		if err := rows.Scan(&id, &mode, &endpoint, &routePending); err != nil {
			return err
		}
		records[indices[id]].PublicEndpoint = endpoint
		records[indices[id]].EdgeMode = mode
		records[indices[id]].ManagedRoutePending = routePending
	}
	return rows.Err()
}
