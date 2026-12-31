package tunnelstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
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
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

var (
	ErrTunnelLeaseOperationInProgress = errors.New("tunnel lease operation is already in progress")
	ErrTunnelLeaseTerminal            = errors.New("tunnel lease is already terminal")
	ErrTunnelLeaseExpired             = errors.New("tunnel lease deadline has passed")
	ErrTunnelLeaseDeadlineExceeded    = errors.New("tunnel lease deadline exceeds user deadline")
	ErrOwnerNotFound                  = errors.New("tunnel lease owner is not owned by this account")
	// ErrOwnerOffline: the account may open tunnels on the machine, which is not connected.
	ErrOwnerOffline                = fmt.Errorf("the machine is offline: %w", ErrOwnerNotFound)
	ErrEndpointConflict            = errors.New("tunnel lease endpoint conflict")
	ErrSelfhostLeaseDomainRequired = fmt.Errorf("%w: self-hosted-only tunnel pools cannot serve a Paperboat-managed temporary tunnel URL; configure a custom tunnel domain, or select managed edge mode", ErrInvalidInput)
)

// TunnelLeaseRecord combines the stable lease row with its lifecycle sidecar.
// Generation is deliberately not exposed by the v1 resource schema, but is
// required for strong HTTP ETags and all lease mutations.
type TunnelLeaseRecord struct {
	dbsqlc.LeasedTunnel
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
	ServiceID        string // the published service it opens, whose address replaces TargetAddress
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
	// OnTeamHost: the machine is its team's. AccountID is then the account its carrier runs under, and the rights are ActorID's.
	OnTeamHost bool
	// SignedByOwner: the owner machine itself sent the request, so it need not be marked online yet.
	SignedByOwner bool
}

// authority is whose rights the create rests on: an account, or a team's machine acting for its team.
func (input CreateTunnelLeaseV1Input) authority() string {
	if input.OnTeamHost {
		return input.ActorID
	}
	return input.AccountID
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

// Twin of tunnelv1 verifyHostWithQueries, kept separate: with $3 a tunnel host must be online, a tunnel host needs an identity key; the creation transaction locks the machine before evaluating this predicate.
// $1 is the account, or a team's machine itself. The second column: it may open tunnels there to everyone.
const leaseMachineAuthoritySQL = `SELECT m.user_id<>$1 OR m.owner_team_id IS NOT NULL,paperboat.tunnel_public_allowed($1,m.owner_team_id,m.id)
 FROM paperboat.user_machines m WHERE m.id=$2 AND (NOT $3::boolean OR (m.state='online' AND m.online))
 AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 AND m.configured_capabilities @> ARRAY['tunnel_host']::text[]
 AND paperboat.tunnel_host_allowed($1,m.id)`

func verifyLeaseMachineAuthority(row interface{ Scan(...any) error }, accessMode string) (bool, error) {
	var shared, public bool
	if err := row.Scan(&shared, &public); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return false, ErrOwnerNotFound
		}
		return false, err
	}
	if !public && accessMode == "public" {
		return false, ErrLeasePublicationDenied
	}
	return shared, nil
}
func (s *Store) VerifyTunnelLeaseOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return orOffline(func(online bool) (bool, error) {
		return verifyWorkspaceLeaseMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, online)
	})
}

// orOffline is verify for an online machine; one refused only for not being online is ErrOwnerOffline.
func orOffline(verify func(online bool) (bool, error)) (bool, error) {
	shared, err := verify(true)
	if !errors.Is(err, ErrOwnerNotFound) {
		return shared, err
	}
	if _, err = verify(false); err == nil {
		err = ErrOwnerOffline
	}
	return false, err
}

// VerifyTunnelLeaseRenewOwnerV1 is the check for a request the owner machine signed itself, which may come before its first
// report has marked it online: the renewal of a lease after a wake, a tunnel opened right after pairing. Revoked, deleted or
// unauthorized owners are still refused.
func (s *Store) VerifyTunnelLeaseRenewOwnerV1(ctx context.Context, accountID, ownerMachineID, accessMode string) (bool, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(ownerMachineID) == "" {
		return false, ErrInvalidInput
	}
	return verifyWorkspaceLeaseMachine(ctx, s.db.Pool(), accountID, ownerMachineID, accessMode, false)
}

// TunnelLeaseStandsV1 is whether a team's running tunnel may go on although its maker may start none now: their SSO sign-in
// in the team ran out, or the machine is the team's and so is the tunnel. The first result is verifyLeaseMachineAuthority's.
func (s *Store) TunnelLeaseStandsV1(ctx context.Context, tunnelID string, requireOnline bool) (shared, stands bool, err error) {
	err = s.db.Pool().QueryRow(ctx, `SELECT m.user_id<>t.account_id OR m.owner_team_id IS NOT NULL,paperboat.workspace_tunnel_stands(t.account_id,t.owner_team_id,t.id)
 FROM paperboat.tunnels t JOIN paperboat.user_machines m ON m.id=t.created_by_host_id WHERE t.id=$1 AND t.owner_team_id IS NOT NULL AND t.deleted_at IS NULL
 AND (NOT $2 OR (m.state='online' AND m.online)) AND m.configured_capabilities @> ARRAY['tunnel_host']::text[]
 AND (m.owner_team_id=t.owner_team_id OR ((t.access_mode<>'public' OR (m.user_id=t.account_id AND m.owner_team_id IS NULL))
  AND NOT paperboat.team_member_sso_ok(t.owner_team_id,t.account_id)))`, tunnelID, requireOnline).Scan(&shared, &stands)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return shared, stands, err
}

// ResolveTunnelLeaseMachineAccountV1 proves the enrollment issuer and exact
// target before selecting the independent resource owner. It also permits
// reading/stopping a revoked lease so its machine can clean up.
func (s *Store) ResolveTunnelLeaseMachineAccountV1(ctx context.Context, issuer, machine, leased string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT p.account_id FROM paperboat.leased_tunnels p JOIN paperboat.user_machines m ON m.id=p.owner_machine_id WHERE p.id=$1 AND m.id=$2 AND m.user_id=$3 AND m.deleted_at IS NULL AND (NOT $4 OR paperboat.workspace_tunnel_stands($3,$5,p.id))`, leased, machine, issuer, selected, nullableText(ws.TeamID)).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrOwnerNotFound
	}
	return account, err
}

func (s *Store) ResolveLeaseManagementAccountV1(ctx context.Context, actor, leased string) (string, error) {
	var account string
	ws, selected := workspace.FromContext(ctx)
	err := s.db.Pool().QueryRow(ctx, `SELECT account_id FROM paperboat.leased_tunnels WHERE id=$2 AND paperboat.tunnel_end_allowed($1,$3,$4,id)`, actor, leased, selected, nullableText(ws.TeamID)).Scan(&account)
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
	return tunnelLeaseRecordFromRow(row), nil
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
			if err := authorizeLeaseCreateTx(ctx, tx, input, ws); err != nil {
				return err
			}
			if err := RequireWorkspacePublisherEntitlementTx(ctx, tx, ws.TeamID); err != nil {
				return err
			}
			if err := RequireMachineTeamRoomTx(ctx, tx, ws.TeamID, input.OwnerMachineID); err != nil {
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
		} else {
			verify := func(online bool) (bool, error) {
				return verifyLeaseMachineAuthority(tx.QueryRow(ctx, leaseMachineAuthoritySQL, input.authority(), input.OwnerMachineID, online), input.AccessMode)
			}
			var err error
			if input.SignedByOwner {
				_, err = verify(false)
			} else {
				_, err = orOffline(verify)
			}
			if err != nil {
				return err
			}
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
			if lease.OwnerSessionKind != input.OwnerSessionKind || lease.OwnerMachineID != input.OwnerMachineID {
				return ErrIdempotencyConflict
			}
			result = CreateTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(lease), Operation: operation, Replayed: true}
			return nil
		}
		if err != nil {
			return translate(err)
		}
		// A new temporary tunnel past the plan's active tunnels limit is refused; a replay
		// of an existing one (above) never is. Its own domains do not count.
		if err := planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, planlimits.Publications); err != nil {
			return err
		}
		if input.OwnerSessionKind != "lazy_runtime" { // whose name is its machine's
			if err := planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, planlimits.Names); err != nil {
				return err
			}
		}

		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
			return err
		}
		if input.ServiceID != "" {
			if input.TargetAddress, err = leaseServiceAddressTx(ctx, tx, input, ws.TeamID); err != nil {
				return err
			}
		}
		if err := createLeasedTunnelTx(ctx, tx, input, ws.TeamID, now); err != nil {
			return err
		}
		if err := endpoints.SyncAgentTunnelTx(ctx, tx, input.OwnerMachineID, input.LeaseID); err != nil {
			return err
		}
		if selected && ws.TeamID != "" && input.OwnerSessionKind != "lazy_runtime" { // whose policy is what the team shares
			if err := BindWorkspacePublisherTx(ctx, tx, ws.TeamID, "tunnel", input.LeaseID, input.AccountID, input.authority()); err != nil {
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
			EventType: "tunnel.started", ChangeType: "create", Outcome: "changed", ResourceID: input.LeaseID,
			IdempotencyKey: input.IdempotencyKey, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: map[string]any{
				"access_mode": input.AccessMode, "persistent": false,
			}, CreatedAt: now,
		}); err != nil {
			return err
		}
		result = CreateTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(lease), Operation: operation}
		return nil
	})
	return result, err
}

// authorizeLeaseCreateTx checks that whoever makes a temporary tunnel may do so on the machine in the selected workspace. A
// machine that acts for its team is no person: nobody's membership or sign-in is asked for. An on-demand tunnel rests on its
// policy (VerifyLazyTunnelLeaseTx).
func authorizeLeaseCreateTx(ctx context.Context, tx *db.Tx, input CreateTunnelLeaseV1Input, ws workspace.Scope) error {
	if input.OwnerSessionKind == "lazy_runtime" {
		return nil
	}
	actor := input.authority()
	if actor != input.OwnerMachineID {
		var actorID string
		if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id=$1 AND status='active' FOR SHARE`, actor).Scan(&actorID); errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrForbidden
		} else if err != nil {
			return err
		}
		if err := workspace.ValidateTx(ctx, tx, actor, ws); err != nil {
			return err
		}
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT workspace_publisher_host_capability_allowed($1,$2,$3,'tunnel_manage')`, actor, nullableText(ws.TeamID), input.OwnerMachineID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return ErrOwnerNotFound
	}
	return nil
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
	tunnel, err := q.CreateTunnel(ctx, dbsqlc.CreateTunnelParams{
		ID: input.LeaseID, AccountID: input.AccountID, OwnerTeamID: nullableText(team), Name: name, DesiredState: "active", AccessMode: input.AccessMode,
		StableEndpointID: "endpoint_" + uuid.NewString(), StableEndpoint: input.Endpoint, CreatedByHostID: input.OwnerMachineID, CreatedByActorID: input.ActorID,
		ExpiresAt: input.UserDeadline, SummaryCode: "pending", Now: now,
	})
	if err != nil {
		return translateTunnelLeaseCreateError(err)
	}
	route := dbsqlc.CreateTunnelRouteParams{
		ID: tunnelv1.DefaultRouteID(input.LeaseID), TunnelID: input.LeaseID, Name: "default", Protocol: "http", MatchType: "managed", MatchHostname: nullableText(hostname),
		Priority: 100, OriginScheme: input.TargetScheme, OriginAddress: input.TargetAddress, PreserveHost: !input.HostHeader.Valid, HostOverride: input.HostHeader,
		TlsVerification: "not_applicable", ConnectTimeoutMs: 10000, IdleTimeoutMs: 90000, DesiredState: "active",
		CreatedByActorID: input.ActorID, UpdatedByActorID: input.ActorID, Now: now, ServiceID: nullableText(input.ServiceID),
	}
	switch input.TargetScheme {
	case "https":
		route.TlsVerification = "system"
	case "tcp": // private only (ValidLeaseTargetV1)
		route.Protocol, route.MatchType, route.MatchHostname, route.PreserveHost = "private_tcp", "catch_all", sql.NullString{}, false
	}
	if _, err := q.CreateTunnelRoute(ctx, route); err != nil {
		return translateTunnelLeaseCreateError(err)
	}
	return translate(CreateConfigGeneration(ctx, q, tunnel, input.ActorID, now))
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
			if err := authorizeMachineLeaseTx(ctx, tx, input.ActorID, input.TunnelID); err != nil {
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
	return RenewTunnelLeaseV1Result{Lease: tunnelLeaseRecordFromRow(lease)}, nil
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
			err := authorizeMachineLeaseTx(ctx, tx, input.ActorID, input.TunnelID)
			if input.ManagementAccountID != "" {
				err = s.authorizeWorkspaceLeaseTx(ctx, tx, input.ManagementAccountID, input.TunnelID)
			}
			if err != nil {
				return err
			}
		}
		if input.ManagementAccountID != "" {
			if err := teams.LockReads(ctx, tx); err != nil {
				return err
			}
			var allowed bool
			ws, selected := workspace.FromContext(ctx)
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM leased_tunnels WHERE id=$1 AND account_id=$2 AND tunnel_end_allowed($3,$4,$5,id))`, input.TunnelID, input.AccountID, input.ManagementAccountID, selected, nullableText(ws.TeamID)).Scan(&allowed); err != nil {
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
		hostname, err := TunnelAddressTx(ctx, tx, input.TunnelID)
		if err != nil {
			return err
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
		meta := map[string]any{"endpoint_released": true}
		if hostname != "" {
			meta["hostname"] = hostname
		}
		if err := insertTunnelLeaseAudit(ctx, q, tunnelLeaseAuditInput{
			ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
			EventType: "tunnel.stopped", ChangeType: "stop", Outcome: "changed", ResourceID: input.TunnelID,
			IdempotencyKey: key, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
			SourceMachineID: input.SourceMachineID, Metadata: meta, CreatedAt: now,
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
	return result, err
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
	return result, err
}

// endReconciledLeasesTx ends the listed leases, which the caller holds locked, for the worker.
func endReconciledLeasesTx(ctx context.Context, tx *db.Tx, input ReconcileTunnelLeasesV1Input, ids []string, reason string, now time.Time) ([]TunnelLeaseRecord, error) {
	event, code := "tunnel."+reason, "tunnel_"+reason
	records := make([]TunnelLeaseRecord, 0, len(ids))
	for _, id := range ids {
		hostname, err := TunnelAddressTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		lease, ended, err := endLeaseTx(ctx, tx, id, reason, now)
		if err != nil {
			return nil, err
		}
		if !ended {
			continue
		}
		records = append(records, tunnelLeaseRecordFromRow(lease))
		metadata := map[string]any{"endpoint_released": true}
		if hostname != "" {
			metadata["hostname"] = hostname
		}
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
	err = audit.WriteTunnelTx(ctx, q, dbsqlc.InsertTunnelAuditEventParams{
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
	return TunnelLeaseRecord{LeasedTunnel: row}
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
// targets are Inbox file ids on the owner machine, and raw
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
		return connectorprotocol.SharedFileIDs(raw) != nil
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
	return (ip.IsLoopback() || allowPrivate && ip.IsPrivate()) && !blockedTarget(host)
}

func blockedTarget(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err != nil || lanaddr.TunnelBlocked(ip)
}

func validLeaseUnixPath(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	return path.IsAbs(raw) && path.Clean(raw) == raw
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
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && (pgErr.ConstraintName == "tunnels_standing_stable_endpoint" || pgErr.ConstraintName == "managed_hostname_reserved") {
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
	err = s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_leases WHERE tunnel_id=$1)`, id).Scan(&temporary)
	return temporary, translate(err)
}

// TunnelPermanent reports whether this is a running tunnel of the machine that no lease ends (any more).
func (s *Store) TunnelPermanent(ctx context.Context, machineID, id string) (permanent bool, err error) {
	err = s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnels t WHERE t.id=$1 AND t.created_by_host_id=$2 AND t.deleted_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM paperboat.tunnel_leases l WHERE l.tunnel_id=t.id))`, id, machineID).Scan(&permanent)
	return permanent, translate(err)
}
