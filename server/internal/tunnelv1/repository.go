package tunnelv1

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	tunnelshared "github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

var (
	ErrEndpointConflict     = errors.New("tunnel endpoint is already allocated")
	ErrConflict             = errors.New("tunnel persistence conflict")
	ErrNameConflict         = errors.New("tunnel name is already in use")
	ErrGenerationConflict   = errors.New("tunnel generation conflict")
	ErrIdempotencyConflict  = previewtunnelstore.ErrIdempotencyConflict
	ErrInvalidInput         = errors.New("invalid tunnel persistence input")
	ErrNotFound             = errors.New("tunnel not found")
	ErrHostNotFound         = errors.New("host is not owned by this account")
	ErrTerminalState        = errors.New("tunnel is already deleted")
	ErrOperationInProgress  = errors.New("tunnel operation is still in progress")
	ErrHostnameModeConflict = errors.New("hostname already uses the other TLS mode on port 443")
	ErrRouteConflict        = errors.New("route conflicts with an existing route")
	ErrDomainConflict       = errors.New("domain binding conflicts with an existing binding")
	// ErrDomainQuarantined (always with ErrDomainConflict): the domain was removed recently and is held
	// before it can be bound again.
	ErrDomainQuarantined      = errors.New("domain was removed recently and is held before it can be added again")
	ErrRouteNotFound          = errors.New("route not found")
	ErrDomainNotFound         = errors.New("domain binding not found")
	ErrPublicListenerCapacity = errors.New("public listener port range is exhausted")
	ErrConfigGenerationChain  = errors.New("tunnel configuration generation chain is incomplete")
	ErrOperatorForbidden      = errors.New("tunnel operator transition forbidden")
)

// ViewFacts is what tunnel views need beyond the tunnel rows, keyed by tunnel id.
type ViewFacts struct {
	AddressChanges  map[string]tunnelshared.AddressChange
	NavigationGated map[string]bool
	// AttachedTeams is the teams the owner attached each tunnel to.
	AttachedTeams map[string][]string
	// EntryRegions is the region of each tunnel with public TCP or UDP ports.
	EntryRegions map[string]EntryRegion
	Targets      map[string]RouteTarget
	// AllowedViewers is how many entries the viewer lists of each limited tunnel hold.
	AllowedViewers map[string]int
}

// RouteTarget is where a tunnel's first route leads on its machine, and how many routes the tunnel has.
type RouteTarget struct {
	Target    tunnelshared.Target
	Routes    int
	Protocols []string // of all its routes, sorted: http, tcp, tls, udp
}

// TunnelRepository is the narrow persistence boundary used by the lifecycle
// service. Keeping it small makes policy tests independent of PostgreSQL while
// keeping all mutation transactions in the SQL implementation.
type TunnelRepository interface {
	ResolveManagementAccount(context.Context, string, string) (string, bool, error)
	VerifyHost(context.Context, string, string) error
	Create(context.Context, CreateRecord) (MutationRecord, error)
	Get(context.Context, string, string) (dbsqlc.Tunnel, error)
	List(context.Context, string, *ListPosition, int) ([]dbsqlc.Tunnel, error)
	Count(context.Context, string) (int, error)
	Patch(context.Context, PatchRecord) (MutationRecord, error)
	// CheckAddress says what the tunnel's address would be with this label (under the base domain of its stored
	// endpoint, not the masked one a self-hosted workspace shows) and whether it could take it.
	CheckAddress(ctx context.Context, accountID, tunnelID, label string) (AddressCheck, error)
	CheckNewAddress(ctx context.Context, accountID, host string) (AddressCheck, error)
	SettleAddressMoves(ctx context.Context, input AddressSettleRecord) error
	// ViewFacts returns, per tunnel id of the account, the address change, whether the Free plan's browser gate applies, the teams it is attached to and where it leads.
	ViewFacts(ctx context.Context, accountID string, tunnelIDs []string) (ViewFacts, error)
	PreviewSource(ctx context.Context, actor, previewID string) (PreviewSource, error)
	SettlePreviewHandovers(ctx context.Context, now time.Time) error
	Transition(context.Context, StateRecord) (MutationRecord, error)
	ReconcileExpired(context.Context, ExpiryRecord) ([]MutationRecord, error)
	HealthFacts(ctx context.Context, accountID, tunnelID string, now time.Time) (HealthFacts, error)
}

type CreateRecord struct {
	OperationID         string
	TunnelID            string
	StableEndpointID    string
	StableEndpoint      string
	AccountID           string
	Name                string
	AccessMode          string
	Origin              OriginRequest
	UDPOrigin           *OriginRequest // a second route, next to a public TCP one
	Region              string
	ChosenAddress       bool // StableEndpoint is the label its creator typed, not a random one
	ExpiresAt           sql.NullTime
	IdempotencyKey      string
	RequestHash         [sha256.Size]byte
	ActorID             string
	AuditActorID        string
	ActorType           string
	HostID              string
	RequestID           string
	CorrelationID       string
	SourceMachineID     string
	AuditEventID        string
	PublicTCPListenerID string
	PublicTCPPortMin    int32
	PublicTCPPortMax    int32
	NewID               func(prefix string) (string, error)
	// Preview is the preview this tunnel takes over (repository_permanent.go), nil for a new address.
	Preview *PreviewSource
}

type PatchRecord struct {
	OperationID  string
	AuditEventID string
	TunnelID     string
	AccountID    string
	Name         *string
	AccessMode   *string
	ExpiresAt    *time.Time
	ExpirySet    bool
	// Subdomain is the validated new label; the repository derives the host from the tunnel's current base domain.
	Subdomain          *string
	AddressPolicy      AddressPolicy
	ExpectedGeneration int64
	IdempotencyKey     string
	RequestHash        [sha256.Size]byte
	ActorID            string
	AuditActorID       string
	ActorType          string
	RequestID          string
	CorrelationID      string
	SourceMachineID    string
	// Now is supplied by the service clock so expiry validation and audit
	// transitions remain deterministic in tests and replay paths.
	Now time.Time
}

type StateRecord struct {
	OperationID        string
	AuditEventID       string
	TunnelID           string
	AccountID          string
	DesiredState       string
	ExpectedGeneration int64
	IdempotencyKey     string
	RequestHash        [sha256.Size]byte
	ActorID            string
	AuditActorID       string
	ActorType          string
	RequestID          string
	CorrelationID      string
	SourceMachineID    string
}

type MutationRecord struct {
	Tunnel    dbsqlc.Tunnel
	Operation dbsqlc.Operation
	Replayed  bool
	Changed   bool
}

type ExpiryRecord struct {
	Now           time.Time
	Limit         int
	ActorID       string
	ActorType     string
	RequestID     string
	CorrelationID string
	NewID         func(prefix string) (string, error)
}

type ListPosition struct {
	CreatedAt time.Time
	ID        string
}

type SQLRepository struct {
	db  *db.DB
	now func() time.Time
}

func NewRepository(database *db.DB) (*SQLRepository, error) {
	if database == nil {
		return nil, fmt.Errorf("%w: database is required", ErrInvalidInput)
	}
	return &SQLRepository{db: database, now: func() time.Time { return time.Now().UTC() }}, nil
}

func (r *SQLRepository) VerifyHost(ctx context.Context, accountID, hostID string) error {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(hostID) == "" {
		return ErrHostNotFound
	}
	return verifyHostWithQueries(ctx, r.db.Queries(), accountID, hostID)
}

// Twin of previewtunnelstore previewMachineAuthoritySQL, kept separate: a tunnel host needs an identity key, a preview host must be online.
func verifyHostWithQueries(ctx context.Context, queries *dbsqlc.Queries, accountID, hostID string) error {
	_, err := queries.GetOwnedActivePreviewTunnelHostV1(ctx, dbsqlc.GetOwnedActivePreviewTunnelHostV1Params{
		HostID: hostID, AccountID: accountID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return deniedHost(ctx, queries, accountID, hostID)
	}
	return translate(err)
}

// HostTeamOwnedError is ErrHostNotFound for a machine that belongs to a team: it has no tunnel access of its own,
// only the team's machine grants, and the owner needs to be told that instead of a bare "forbidden".
type HostTeamOwnedError struct{ Team string }

func (e *HostTeamOwnedError) Error() string { return "host machine is owned by team " + e.Team }
func (e *HostTeamOwnedError) Unwrap() error { return ErrHostNotFound }

// deniedHost explains why a host may not create tunnels: ErrHostNotFound, or HostTeamOwnedError when the
// account's own machine belongs to a team.
func deniedHost(ctx context.Context, queries *dbsqlc.Queries, accountID, hostID string) error {
	team, err := queries.GetTeamOwnerOfHostV1(ctx, dbsqlc.GetTeamOwnerOfHostV1Params{HostID: hostID, AccountID: accountID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && team == "") {
		return ErrHostNotFound
	}
	if err != nil {
		return translate(err)
	}
	return &HostTeamOwnedError{Team: team}
}

func (r *SQLRepository) Get(ctx context.Context, accountID, tunnelID string) (dbsqlc.Tunnel, error) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(tunnelID) == "" {
		return dbsqlc.Tunnel{}, ErrInvalidInput
	}
	if ws, selected := workspace.FromContext(ctx); selected {
		actor := accountID
		if management, ok := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope); ok {
			actor = management.actor
		}
		var allowed bool
		if err := r.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnels WHERE id=$3 AND account_id=$4 AND paperboat.workspace_tunnel_management_allowed($1,$2,id))`, actor, nullableString(ws.TeamID), tunnelID, accountID).Scan(&allowed); err != nil {
			return dbsqlc.Tunnel{}, err
		}
		if !allowed {
			return dbsqlc.Tunnel{}, ErrNotFound
		}
	}
	if err := RefreshHealth(ctx, r.db.Pool(), accountID, []string{tunnelID}, r.now().UTC()); err != nil {
		return dbsqlc.Tunnel{}, err
	}
	tunnel, err := r.db.Queries().GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: tunnelID, AccountID: accountID})
	if err == nil {
		rows := []dbsqlc.Tunnel{tunnel}
		err = r.decoratePublicEndpoints(ctx, rows)
		tunnel = rows[0]
	}
	return tunnel, translate(err)
}

// List is the twin of previewtunnelstore ListPreviewLeasesV1: manageable_tunnel_ids and manageable_preview_ids stay separate (different base tables, same rule CTEs); a filter or policy change lands in both.
func (r *SQLRepository) List(ctx context.Context, accountID string, after *ListPosition, limit int) ([]dbsqlc.Tunnel, error) {
	if strings.TrimSpace(accountID) == "" || limit < 1 || limit > previewtunnelapi.MaximumPageLimit+1 {
		return nil, ErrInvalidInput
	}
	var afterCreatedAt sql.NullTime
	var afterID sql.NullString
	if after != nil {
		if after.ID == "" || after.CreatedAt.IsZero() {
			return nil, ErrInvalidInput
		}
		afterCreatedAt = sql.NullTime{Time: after.CreatedAt.UTC(), Valid: true}
		afterID = nullableString(after.ID)
	}
	ws, selected := workspace.FromContext(ctx)
	filters := workspace.InventoryFiltersFromContext(ctx)
	params := dbsqlc.ListPreviewTunnelsV1Params{
		AccountID: accountID, AfterCreatedAt: afterCreatedAt, AfterID: afterID, RowLimit: int32(limit), WorkspaceSet: selected, WorkspaceTeamID: nullableString(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	}
	items, err := r.listTunnelPage(ctx, params)
	if err != nil {
		return nil, translate(err)
	}
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	if len(ids) > 0 {
		owners := make(map[string][]string)
		for _, item := range items {
			owners[item.AccountID] = append(owners[item.AccountID], item.ID)
		}
		for owner, ownedIDs := range owners {
			if err := RefreshHealth(ctx, r.db.Pool(), owner, ownedIDs, r.now().UTC()); err != nil {
				return nil, err
			}
		}
		items, err = r.listTunnelPage(ctx, params)
	}
	if err == nil {
		err = r.decoratePublicEndpoints(ctx, items)
	}
	return items, translate(err)
}

// Count is how many tunnels List pages through for the account with the request's workspace and filters.
func (r *SQLRepository) Count(ctx context.Context, accountID string) (int, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, ErrInvalidInput
	}
	ws, selected := workspace.FromContext(ctx)
	filters := workspace.InventoryFiltersFromContext(ctx)
	total, err := r.db.Queries().CountPreviewTunnelsV1(ctx, dbsqlc.CountPreviewTunnelsV1Params{
		AccountID: accountID, WorkspaceSet: selected, WorkspaceTeamID: nullableString(ws.TeamID), Q: filters.Q, State: filters.State, Owner: filters.Owner, MachineID: filters.MachineID, ScopedToken: auth.ScopedToken(ctx),
	})
	return int(total), translate(err)
}

func (r *SQLRepository) listTunnelPage(ctx context.Context, params dbsqlc.ListPreviewTunnelsV1Params) ([]dbsqlc.Tunnel, error) {
	rows, err := r.db.Queries().ListPreviewTunnelsV1(ctx, params)
	if err != nil {
		return nil, err
	}
	items := make([]dbsqlc.Tunnel, len(rows))
	for i, row := range rows {
		items[i] = dbsqlc.Tunnel(row)
	}
	return items, nil
}

// DefaultTunnelAccess is who can open a new tunnel that names no access mode: the selected workspace's policy.
func (r *SQLRepository) DefaultTunnelAccess(ctx context.Context, account string) (string, error) {
	ws, _ := workspace.FromContext(ctx)
	access, err := teams.DefaultAccess(ctx, r.db, teams.Workspace{TeamID: ws.TeamID, Owner: account})
	return access.Tunnels, err
}

func (r *SQLRepository) Create(ctx context.Context, input CreateRecord) (MutationRecord, error) {
	if err := validateCreateRecord(input); err != nil {
		return MutationRecord{}, err
	}
	var result MutationRecord
	if input.Preview != nil { // the preview may be shared with other teams, and the tunnel counts against each
		ctx = context.WithValue(ctx, everyTeamKey{}, true)
	}
	err := r.inMachineTx(ctx, input.HostID, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTunnelManagementTx(ctx, tx); err != nil {
			return err
		}
		queries := tx.Queries()
		ws, selected := workspace.FromContext(ctx)
		if selected {
			if err := teams.LockFor(ctx, tx, ws.TeamID); err != nil {
				return err
			}
			if err := workspace.ValidateTx(ctx, tx, input.AccountID, ws); err != nil {
				return err
			}
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT workspace_publisher_host_capability_allowed($1,$2,$3,'tunnel_manage')`, input.AccountID, nullableString(ws.TeamID), input.HostID).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return deniedHost(ctx, queries, input.AccountID, input.HostID)
			}
			if err := previewtunnelstore.RequireWorkspacePublisherEntitlementTx(ctx, tx, ws.TeamID); err != nil {
				return err
			}
		}
		// Public publication always requires the personal target owner.
		if input.AccessMode == AccessPublic {
			var personal bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_machines WHERE id=$1 AND user_id=$2 AND owner_team_id IS NULL)`, input.HostID, input.AccountID).Scan(&personal); err != nil {
				return err
			}
			if !personal {
				return ErrMachinePublicationDenied
			}
		}
		// Recheck and lock the structural host identity inside the create
		// transaction. The preflight service check alone would allow a
		// concurrent revoke/delete to race the durable tunnel insert.
		if err := verifyHostWithQueries(ctx, queries, input.AccountID, input.HostID); err != nil {
			return err
		}
		operation, replayed, err := beginOperation(ctx, queries, operationInput{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "tunnel.create", CorrelationID: input.CorrelationID,
		})
		if err != nil {
			return err
		}
		if replayed {
			if !operation.ResourceID.Valid {
				return ErrOperationInProgress
			}
			tunnel, getErr := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: operation.ResourceID.String, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			if selected && tunnel.OwnerTeamID != nullableString(ws.TeamID) {
				return ErrIdempotencyConflict
			}
			result = MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true}
			return nil
		}
		if input.Preview != nil {
			if err := claimPreviewTx(ctx, tx, input); err != nil {
				return err
			}
		}
		// A new tunnel counts with previews against the plan's active publications limit.
		if err := planlimits.CheckTx(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, planlimits.Publications); err != nil {
			return err
		}
		for _, origin := range input.origins() {
			if err := checkAbusedService(origin.Scheme, origin.Address, origin.AcknowledgeAbuseRisk); err != nil {
				return err
			}
			if input.AccessMode == AccessPublic {
				if err := checkPublicPortLimit(ctx, tx, planlimits.Scope{Account: input.AccountID, Team: ws.TeamID}, input.TunnelID, origin.Scheme); err != nil {
					return err
				}
			}
		}
		if input.ChosenAddress {
			if err := checkChosenAddressTx(ctx, tx, input.AccountID, ws.TeamID, input.StableEndpoint); err != nil {
				return err
			}
		}

		now := r.now().UTC()
		tunnel, err := queries.CreatePreviewTunnel(ctx, dbsqlc.CreatePreviewTunnelParams{
			ID: input.TunnelID, AccountID: input.AccountID, OwnerTeamID: nullableString(ws.TeamID), Name: input.Name,
			DesiredState: DesiredActive, AccessMode: input.AccessMode,
			StableEndpointID: input.StableEndpointID, StableEndpoint: input.StableEndpoint,
			CreatedByHostID: input.HostID, CreatedByActorID: input.ActorID,
			ExpiresAt: input.ExpiresAt, SummaryCode: "pending", Now: now,
		})
		if err != nil {
			return translate(err)
		}
		if selected && ws.TeamID != "" {
			if err := previewtunnelstore.BindWorkspacePublisherTx(ctx, tx, ws.TeamID, "tunnel", tunnel.ID, input.AccountID); err != nil {
				return err
			}
		}
		if err := chooseEntryRegionTx(ctx, tx, tunnel.ID, input.Region); err != nil {
			return err
		}
		route, err := createInitialRoute(ctx, queries, input, tunnel, now)
		if err != nil {
			return err
		}
		if input.Preview != nil {
			if err := movePreviewAccessTx(ctx, tx, input.Preview.ID, tunnel, route, now); err != nil {
				return err
			}
		}
		routes := []dbsqlc.TunnelRoute{route}
		if input.UDPOrigin != nil {
			udp, err := createSecondRoute(ctx, queries, input, tunnel, now)
			if err != nil {
				return err
			}
			routes = append(routes, udp)
		}
		if err := createInitialConfigGeneration(ctx, queries, input, tunnel, routes, now); err != nil {
			return err
		}
		if err := syncEngine(ctx, tx, tunnel); err != nil {
			return err
		}
		metadata := map[string]any{"access_mode": input.AccessMode, "generation": tunnel.Generation}
		if input.Preview != nil {
			metadata["from_preview"] = input.Preview.ID
		}
		if err := insertAudit(ctx, queries, input.AuditEventID, input.AccountID, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
			"tunnel.created", "create", "changed", tunnel.ID, input.IdempotencyKey, input.RequestID,
			input.CorrelationID, input.SourceMachineID, now, metadata); err != nil {
			return err
		}
		operation, err = advanceOperation(ctx, queries, operation.ID, tunnel.ID, "connecting", 40, now)
		if err != nil {
			return err
		}
		result = MutationRecord{Tunnel: tunnel, Operation: operation, Changed: true}
		return nil
	})
	if err == nil {
		rows := []dbsqlc.Tunnel{result.Tunnel}
		err = r.decoratePublicEndpoints(ctx, rows)
		result.Tunnel = rows[0]
	}
	return result, err
}

func (r *SQLRepository) Patch(ctx context.Context, input PatchRecord) (MutationRecord, error) {
	if err := validatePatchRecord(input); err != nil {
		return MutationRecord{}, err
	}
	var result MutationRecord
	machine, err := r.tunnelMachine(ctx, input.TunnelID)
	if err != nil {
		return MutationRecord{}, err
	}
	err = r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTunnelManagementTx(ctx, tx); err != nil {
			return err
		}
		queries := tx.Queries()
		operation, replayed, err := beginOperation(ctx, queries, operationInput{
			ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
			RequestHash: input.RequestHash, OperationType: "tunnel.patch", CorrelationID: input.CorrelationID,
		})
		if err != nil {
			return err
		}
		if replayed {
			if !operation.ResourceID.Valid || operation.ResourceID.String != input.TunnelID {
				return ErrIdempotencyConflict
			}
			tunnel, getErr := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: input.TunnelID, AccountID: input.AccountID})
			if getErr != nil {
				return translate(getErr)
			}
			result = MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true, Changed: operation.Outcome == "changed"}
			return nil
		}

		current, err := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: input.TunnelID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		if current.DesiredState == DesiredDeleted {
			return ErrTerminalState
		}
		if current.Generation != input.ExpectedGeneration {
			return ErrGenerationConflict
		}
		// An expired tunnel is not counted, so a new end brings it back like a resume.
		if input.ExpirySet && current.DesiredState == DesiredActive && current.ExpiresAt.Valid && !current.ExpiresAt.Time.After(r.now()) {
			if err := planlimits.CheckRawTunnelBackTx(ctx, tx, planlimits.Scope{Account: current.AccountID, Team: current.OwnerTeamID.String}, current.ID, true); err != nil {
				return err
			}
		}
		// Changing audience must never silently convert a private TCP route into
		// a publication (or hide a public listener behind private semantics).
		if input.AccessMode != nil && *input.AccessMode != current.AccessMode {
			hasTCPRoute, routeErr := queries.HasActivePrivateTCPRouteV1(ctx, current.ID)
			if routeErr != nil {
				return translate(routeErr)
			}
			if hasTCPRoute {
				return fmt.Errorf("%w: remove TCP, UDP and catch-all routes before changing tunnel access mode", ErrInvalidInput)
			}
		}
		var newHost string
		if input.Subdomain != nil {
			var fixed bool
			if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_edge_mode(t.account_id,paperboat.publication_workspace_team('tunnel',t.id))='self-hosted-only' OR `+portsOnlySQL+` FROM paperboat.tunnels t WHERE t.id=$1`, current.ID).Scan(&fixed); err != nil {
				return translate(err)
			}
			if fixed {
				return ErrAddressUnavailable
			}
			newHost = addressHost(current.StableEndpoint, *input.Subdomain)
		}
		moveAddress := newHost != "" && "https://"+newHost != current.StableEndpoint
		oldEndpoint := current.StableEndpoint
		addressMoving := false
		changed := patchChanges(current, input) || moveAddress
		now := r.now().UTC()
		if changed {
			updated, updateErr := updateTunnelFields(ctx, tx, input, now)
			if updateErr != nil {
				return updateErr
			}
			current = updated
			if moveAddress {
				if current, addressMoving, err = startAddressMoveTx(ctx, tx, current, newHost, input.ActorID, operation.ID, input.AddressPolicy, now); err != nil {
					return err
				}
			}
			if err := createResourceConfigGeneration(ctx, queries, current, input.ActorID, now); err != nil {
				return err
			}
			if err := syncEngine(ctx, tx, current); err != nil {
				return err
			}
		}
		outcome := "unchanged"
		if changed {
			outcome = "changed"
		}
		if changed {
			operation, err = advanceOperation(ctx, queries, operation.ID, current.ID, "connecting", 60, now)
		} else {
			operation, err = completeOperation(ctx, queries, operation.ID, current.ID, "ready", outcome, now)
		}
		if err != nil {
			return err
		}
		if err := insertAudit(ctx, queries, input.AuditEventID, input.AccountID, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
			"tunnel.updated", "update", outcome, current.ID, input.IdempotencyKey, input.RequestID,
			input.CorrelationID, input.SourceMachineID, now, map[string]any{
				"generation": current.Generation, "desired_state": current.DesiredState,
			}); err != nil {
			return err
		}
		if moveAddress {
			// A move that keeps the old address up until the edges serve the new one is completed (or undone) later by
			// SettleAddressMoves, which records the outcome.
			event := "tunnel.address_changed"
			if addressMoving {
				event = "tunnel.address_change_started"
			}
			if err := insertAudit(ctx, queries, input.AuditEventID+".address", input.AccountID, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
				event, "update", "changed", current.ID, input.IdempotencyKey, input.RequestID,
				input.CorrelationID, input.SourceMachineID, now, map[string]any{
					"generation": current.Generation, "previous_hostname": strings.TrimPrefix(oldEndpoint, "https://"), "hostname": newHost,
				}); err != nil {
				return err
			}
		}
		result = MutationRecord{Tunnel: current, Operation: operation, Changed: changed}
		return nil
	})
	if err == nil {
		rows := []dbsqlc.Tunnel{result.Tunnel}
		err = r.decoratePublicEndpoints(ctx, rows)
		result.Tunnel = rows[0]
	}
	return result, err
}

func (r *SQLRepository) Transition(ctx context.Context, input StateRecord) (MutationRecord, error) {
	if err := validateStateRecord(input); err != nil {
		return MutationRecord{}, err
	}
	var result MutationRecord
	machine, err := r.tunnelMachine(ctx, input.TunnelID)
	if err != nil {
		return MutationRecord{}, err
	}
	err = r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
		if err := authorizeTunnelManagementTx(ctx, tx); err != nil {
			return err
		}
		var err error
		result, err = transitionTx(ctx, tx, input, r.now().UTC())
		return err
	})
	if err == nil {
		rows := []dbsqlc.Tunnel{result.Tunnel}
		err = r.decoratePublicEndpoints(ctx, rows)
		result.Tunnel = rows[0]
	}
	return result, err
}

// OperatorTransitionTx applies the ordinary tunnel transition contract after
// checking current global operator authority and resolving the tunnel's real
// owning account. The caller supplies the transaction so its receipt and the
// tunnel config/outbox/audit changes commit atomically.
func OperatorTransitionTx(ctx context.Context, tx *db.Tx, actor, key, target, reason string, expectedGeneration int64, desiredState string) (MutationRecord, error) {
	if tx == nil || strings.TrimSpace(actor) == "" || strings.TrimSpace(key) == "" || strings.TrimSpace(target) == "" || strings.TrimSpace(reason) == "" || expectedGeneration < 1 || (desiredState != DesiredPaused && desiredState != DesiredActive) {
		return MutationRecord{}, ErrInvalidInput
	}
	var role, status, accountID string
	if err := tx.QueryRow(ctx, `SELECT role,status FROM operator_accounts WHERE id=$1`, actor).Scan(&role, &status); err != nil {
		if err == pgx.ErrNoRows {
			return MutationRecord{}, ErrOperatorForbidden
		}
		return MutationRecord{}, err
	}
	if status != "active" || (role != "admin" && role != "operations") {
		return MutationRecord{}, ErrOperatorForbidden
	}
	if err := tx.QueryRow(ctx, `SELECT account_id FROM tunnels WHERE id=$1`, target).Scan(&accountID); err == pgx.ErrNoRows {
		return MutationRecord{}, ErrNotFound
	} else if err != nil {
		return MutationRecord{}, err
	}
	hash := sha256.Sum256([]byte(strings.Join([]string{desiredState, target, fmt.Sprint(expectedGeneration), reason}, "\x00")))
	digest := shortDigest(actor + "\x00" + key)
	input := StateRecord{OperationID: "op_" + digest, AuditEventID: "aud_" + shortDigest("audit\x00"+digest), TunnelID: target, AccountID: accountID, DesiredState: desiredState, ExpectedGeneration: expectedGeneration, IdempotencyKey: "operator:" + digest, RequestHash: hash, ActorID: actor, ActorType: "admin", CorrelationID: "operator:" + digest}
	return transitionTx(ctx, tx, input, time.Now().UTC())
}

func transitionTx(ctx context.Context, tx *db.Tx, input StateRecord, now time.Time) (MutationRecord, error) {
	var result MutationRecord
	queries := tx.Queries()
	operation, replayed, err := beginOperation(ctx, queries, operationInput{
		ID: input.OperationID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash, OperationType: "tunnel." + stateOperationName(input.DesiredState), CorrelationID: input.CorrelationID,
	})
	if err != nil {
		return result, err
	}
	if replayed {
		if !operation.ResourceID.Valid || operation.ResourceID.String != input.TunnelID {
			return result, ErrIdempotencyConflict
		}
		tunnel, getErr := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: input.TunnelID, AccountID: input.AccountID})
		if getErr != nil {
			return result, translate(getErr)
		}
		result = MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true, Changed: operation.Outcome == "changed"}
		return result, nil
	}

	current, err := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: input.TunnelID, AccountID: input.AccountID})
	if err != nil {
		return result, translate(err)
	}
	if current.DesiredState != DesiredDeleted && current.Generation != input.ExpectedGeneration {
		return result, ErrGenerationConflict
	}
	if input.DesiredState != DesiredDeleted && current.DesiredState == DesiredDeleted {
		return result, ErrTerminalState
	}
	previousState := current.DesiredState
	changed := current.DesiredState != input.DesiredState
	if changed {
		if input.DesiredState == DesiredActive {
			if err := planlimits.CheckRawTunnelBackTx(ctx, tx, planlimits.Scope{Account: current.AccountID, Team: current.OwnerTeamID.String}, current.ID, true); err != nil {
				return result, err
			}
		}
		updated, updateErr := queries.UpdatePreviewTunnelDesiredState(ctx, dbsqlc.UpdatePreviewTunnelDesiredStateParams{
			DesiredState: input.DesiredState, Now: now, ID: input.TunnelID,
			AccountID: input.AccountID, ExpectedGeneration: input.ExpectedGeneration,
		})
		if errors.Is(updateErr, pgx.ErrNoRows) {
			return result, ErrGenerationConflict
		}
		if updateErr != nil {
			return result, translate(updateErr)
		}
		current = updated
		if input.DesiredState == DesiredDeleted {
			if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_domains SET conflict_state='quarantined',
 quarantine_until=$3, generation=generation+1, deleted_at=$4, updated_at=$4
 WHERE account_id=$1 AND tunnel_id=$2 AND deleted_at IS NULL`, input.AccountID, input.TunnelID, now.Add(previewtunnelstore.DomainQuarantine), now); err != nil {
				return result, err
			}
			if err := tunnelcert.RevokeDurableCertificatesTx(ctx, tx, input.AccountID, input.TunnelID, "", now); err != nil {
				return result, err
			}
			if err := queries.DeleteAllTunnelRoutesV1(ctx, dbsqlc.DeleteAllTunnelRoutesV1Params{TunnelID: input.TunnelID, Now: sql.NullTime{Time: now, Valid: true}}); err != nil {
				return result, translate(err)
			}
		}
		if err := createResourceConfigGeneration(ctx, queries, current, input.ActorID, now); err != nil {
			return result, err
		}
		if err := syncEngine(ctx, tx, current); err != nil {
			return result, err
		}
	}
	outcome := "unchanged"
	if changed {
		outcome = "changed"
	}
	if changed {
		phase := "connecting"
		if input.DesiredState == DesiredPaused || input.DesiredState == DesiredDeleted {
			phase = "draining"
		}
		operation, err = advanceOperation(ctx, queries, operation.ID, current.ID, phase, 60, now)
	} else {
		operation, err = completeOperation(ctx, queries, operation.ID, current.ID, "ready", outcome, now)
	}
	if err != nil {
		return result, err
	}
	eventType := "tunnel." + stateOperationName(input.DesiredState)
	// An operator's change is recorded by operatoractions, with the reason and note.
	if input.ActorType != string(audit.ActorAdmin) {
		if err := insertAudit(ctx, queries, input.AuditEventID, input.AccountID, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
			eventType, stateOperationName(input.DesiredState), outcome, current.ID, input.IdempotencyKey, input.RequestID,
			input.CorrelationID, input.SourceMachineID, now, map[string]any{
				"previous_state": previousState,
				"desired_state":  current.DesiredState,
				"generation":     current.Generation,
			}); err != nil {
			return result, err
		}
	}
	if changed {
		// The tunnel's own log says who stopped, paused or resumed it (pb tunnel logs).
		if err := insertResourceLog(ctx, queries, resourceAuditInput{AuditEventID: input.AuditEventID, AccountID: input.AccountID, TunnelID: current.ID,
			EventType: eventType, CorrelationID: input.CorrelationID, Now: now, Message: "The tunnel was " + stateOperationName(input.DesiredState) + "."}); err != nil {
			return result, err
		}
	}
	result = MutationRecord{Tunnel: current, Operation: operation, Changed: changed}
	return result, nil
}

// syncEngine makes the tunnel's change reach the endpoint engine in the same transaction, so a
// pause, route edit or new tunnel does not wait for the agent's next attachment check.
func syncEngine(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel) error {
	return endpoints.SyncAgentTunnelTx(ctx, tx, tunnel.CreatedByHostID, tunnel.ID)
}

func shortDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

// ReconcileExpired marks the observed tunnel summary as expired without
// changing durable desired_state, generation, endpoint identity, routes, or
// domains. Row locks and SKIP LOCKED make concurrent workers safe; the
// deterministic operation key makes a retried worker idempotent.
func (r *SQLRepository) ReconcileExpired(ctx context.Context, input ExpiryRecord) ([]MutationRecord, error) {
	if input.Now.IsZero() {
		input.Now = r.now().UTC()
	}
	if input.Limit < 1 || input.Limit > 200 || strings.TrimSpace(input.ActorID) == "" || !validActorType(input.ActorType) || strings.TrimSpace(input.CorrelationID) == "" {
		return nil, ErrInvalidInput
	}
	if input.NewID == nil {
		input.NewID = randomID
	}
	var result []MutationRecord
	err := r.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		result = nil
		if err := authorizeTunnelManagementTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Queries().ListExpiredPreviewTunnelsV1(ctx, dbsqlc.ListExpiredPreviewTunnelsV1Params{
			Now: sql.NullTime{Time: input.Now.UTC(), Valid: true}, RowLimit: int32(input.Limit),
		})
		if err != nil {
			return translate(err)
		}
		for _, tunnel := range rows {
			if !tunnel.ExpiresAt.Valid {
				continue
			}
			operationKey := "tunnel.expire:" + tunnel.ID + ":" + tunnel.ExpiresAt.Time.UTC().Format(time.RFC3339Nano)
			hash := sha256.Sum256([]byte(operationKey))
			operationID, idErr := input.NewID("operation")
			if idErr != nil {
				return idErr
			}
			auditID, idErr := input.NewID("event")
			if idErr != nil {
				return idErr
			}
			operation, replayed, opErr := beginOperation(ctx, tx.Queries(), operationInput{
				ID: operationID, AccountID: tunnel.AccountID, IdempotencyKey: operationKey,
				RequestHash: hash, OperationType: "tunnel.expire", CorrelationID: input.CorrelationID,
			})
			if opErr != nil {
				return opErr
			}
			if replayed {
				result = append(result, MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true, Changed: operation.Outcome == "changed"})
				continue
			}
			now := input.Now.UTC()
			updated, updateErr := tx.Queries().MarkExpiredPreviewTunnelV1(ctx, dbsqlc.MarkExpiredPreviewTunnelV1Params{
				Now: now, ID: tunnel.ID, AccountID: tunnel.AccountID,
			})
			if errors.Is(updateErr, pgx.ErrNoRows) {
				// Another worker can only reach this branch after the lock is
				// released, but treating it as an unchanged result keeps expiry
				// repair idempotent if a future query shape changes.
				updated = tunnel
			} else if updateErr != nil {
				return translate(updateErr)
			}
			if err := RefreshHealth(ctx, tx, tunnel.AccountID, []string{tunnel.ID}, now); err != nil {
				return err
			}
			operation, err = completeOperation(ctx, tx.Queries(), operation.ID, updated.ID, "ready", expiryOutcome(tunnel, updated), now)
			if err != nil {
				return err
			}
			if err := insertAudit(ctx, tx.Queries(), auditID, updated.AccountID, input.ActorID, input.ActorType,
				"tunnel.expired", "expire", expiryOutcome(tunnel, updated), updated.ID, operationKey, input.RequestID,
				input.CorrelationID, "", now, map[string]any{
					"expires_at":    tunnel.ExpiresAt.Time.UTC().Format(time.RFC3339Nano),
					"desired_state": updated.DesiredState,
					"generation":    updated.Generation,
				}); err != nil {
				return err
			}
			result = append(result, MutationRecord{Tunnel: updated, Operation: operation, Changed: expiryOutcome(tunnel, updated) == "changed"})
		}
		return nil
	})
	return result, translate(err)
}

type operationInput struct {
	ID             string
	AccountID      string
	IdempotencyKey string
	RequestHash    [sha256.Size]byte
	OperationType  string
	CorrelationID  string
}

func beginOperation(ctx context.Context, queries *dbsqlc.Queries, input operationInput) (dbsqlc.Operation, bool, error) {
	operation, replayed, err := previewtunnelstore.BeginOperation(ctx, queries, dbsqlc.CreatePreviewTunnelOperationParams{
		ID: input.ID, AccountID: input.AccountID, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash[:], OperationType: input.OperationType, ResourceKind: "tunnel",
		Phase: "persisting", State: "running", Progress: 20, Outcome: "unchanged", CorrelationID: input.CorrelationID,
	}, false)
	return operation, replayed, translate(err)
}

func completeOperation(ctx context.Context, queries *dbsqlc.Queries, operationID, resourceID, phase, outcome string, now time.Time) (dbsqlc.Operation, error) {
	operation, err := queries.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
		ResourceID: sql.NullString{String: resourceID, Valid: true}, Phase: phase, State: "succeeded",
		Progress: 100, Outcome: outcome, ResultReference: sql.NullString{String: resourceID, Valid: true},
		UpdatedAt: now, CompletedAt: sql.NullTime{Time: now, Valid: true}, ID: operationID,
	})
	return operation, translate(err)
}

// advanceOperation deliberately reuses the generated completion query while
// keeping the operation running. This keeps the operation update in the same
// sqlc source of truth as terminal completion and leaves completed_at NULL
// until a reconciler observes readiness or drain completion.
func advanceOperation(ctx context.Context, queries *dbsqlc.Queries, operationID, resourceID, phase string, progress int16, now time.Time) (dbsqlc.Operation, error) {
	operation, err := queries.CompletePreviewTunnelOperation(ctx, dbsqlc.CompletePreviewTunnelOperationParams{
		ResourceID: sql.NullString{String: resourceID, Valid: true}, Phase: phase, State: "running",
		Progress: progress, Outcome: "changed", ResultReference: sql.NullString{},
		UpdatedAt: now.UTC(), CompletedAt: sql.NullTime{}, ID: operationID,
	})
	return operation, translate(err)
}

func insertAudit(ctx context.Context, queries *dbsqlc.Queries, id, accountID, actorID, actorType, eventType, changeType, outcome, resourceID, idempotencyKey, requestID, correlationID, sourceMachineID string, createdAt time.Time, metadata map[string]any) error {
	safe, err := previewtunnelapi.SafeMetadata(metadata)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(safe)
	if err != nil {
		return fmt.Errorf("encode tunnel audit metadata: %w", err)
	}
	err = audit.WriteTunnelTx(ctx, queries, dbsqlc.InsertPreviewTunnelAuditEventParams{
		ID: id, AccountID: nullableString(accountID), ActorID: nullableString(actorID),
		ActorUserID: actorUserID(actorType, actorID), ActorType: actorType, EventType: eventType,
		ChangeType: changeType, Outcome: outcome, ResourceType: "tunnel", ResourceID: resourceID,
		IdempotencyKey: nullableString(idempotencyKey), RequestID: nullableString(requestID),
		CorrelationID: nullableString(correlationID), SourceMachineID: nullableString(sourceMachineID),
		Metadata: encoded, CreatedAt: createdAt.UTC(),
	})
	return translate(err)
}

func createInitialRoute(ctx context.Context, queries *dbsqlc.Queries, input CreateRecord, tunnel dbsqlc.Tunnel, now time.Time) (dbsqlc.TunnelRoute, error) {
	parsed, err := url.Parse(tunnel.StableEndpoint)
	if err != nil || parsed.Hostname() == "" {
		return dbsqlc.TunnelRoute{}, fmt.Errorf("%w: stable endpoint hostname is invalid", ErrInvalidInput)
	}
	preserveHost := true
	if input.Origin.PreserveHost != nil {
		preserveHost = *input.Origin.PreserveHost
	}
	var hostOverride sql.NullString
	if input.Origin.HostOverride != nil {
		hostOverride = nullableString(*input.Origin.HostOverride)
	}
	protocol := "http"
	matchType := "managed"
	matchHostname := nullableString(strings.ToLower(parsed.Hostname()))
	tlsVerification := "not_applicable"
	if input.Origin.Scheme == "https" {
		tlsVerification = "system"
	}
	idleTimeout := int32(90_000)
	if input.Origin.Scheme == "udp" {
		idleTimeout = udpIdleTimeoutMS
	}
	if publicPortProtocol(input.Origin.Scheme) {
		preserveHost = false
		if input.AccessMode == AccessPrivate {
			protocol = "private_tcp"
			matchType = "catch_all"
			matchHostname = sql.NullString{}
		} else {
			protocol = input.Origin.Scheme
			if input.NewID == nil {
				return dbsqlc.TunnelRoute{}, ErrInvalidInput
			}
			input.PublicTCPListenerID, err = input.NewID("listener")
			if err != nil {
				return dbsqlc.TunnelRoute{}, err
			}
		}
	}
	return queries.CreatePreviewTunnelRoute(ctx, dbsqlc.CreatePreviewTunnelRouteParams{
		ID: newRouteID(tunnel.ID), TunnelID: tunnel.ID, Name: "default", Protocol: protocol,
		MatchType: matchType, MatchHostname: matchHostname,
		Priority: 100, OriginScheme: input.Origin.Scheme, OriginAddress: input.Origin.Address,
		PreserveHost: preserveHost, HostOverride: hostOverride, TlsVerification: tlsVerification,
		ConnectTimeoutMs: 10000, IdleTimeoutMs: idleTimeout,
		DesiredState: DesiredActive, CreatedByActorID: input.ActorID, UpdatedByActorID: input.ActorID, Now: now,
		PublicTcpListenerID: nullableString(input.PublicTCPListenerID), PublicTcpPortMin: input.PublicTCPPortMin, PublicTcpPortMax: input.PublicTCPPortMax,
	})
}

// createSecondRoute adds the UDP route of a TCP and UDP tunnel. It gets the TCP route's port number, which is this tunnel's.
func createSecondRoute(ctx context.Context, queries *dbsqlc.Queries, input CreateRecord, tunnel dbsqlc.Tunnel, now time.Time) (dbsqlc.TunnelRoute, error) {
	listener, err := input.NewID("listener")
	if err != nil {
		return dbsqlc.TunnelRoute{}, err
	}
	route, err := queries.CreateTunnelRouteV1(ctx, createRouteParams(RouteRecord{RouteID: "rte_" + tunnel.ID + "_udp", TunnelID: tunnel.ID, Name: "udp", Protocol: "udp",
		MatchType: "managed", Hostname: nullableString(strings.TrimPrefix(tunnel.StableEndpoint, "https://")), Priority: 100,
		Origin: RouteOriginRequest{Scheme: "udp", Address: input.UDPOrigin.Address}, ConnectTimeoutMS: 10000, IdleTimeoutMS: udpIdleTimeoutMS,
		ActorID: input.ActorID, Now: now, PublicTCPListenerID: listener, PublicTCPPortMin: input.PublicTCPPortMin, PublicTCPPortMax: input.PublicTCPPortMax}))
	if errors.Is(err, pgx.ErrNoRows) {
		return route, ErrPublicListenerCapacity
	}
	return route, translate(err)
}

const configGenerationRetention = 90 * 24 * time.Hour

// createInitialConfigGeneration commits the first complete desired-state
// snapshot with the tunnel and its routes. It remains pending until a connector
// validates/applies it, so API persistence never masquerades as readiness.
func createInitialConfigGeneration(ctx context.Context, queries *dbsqlc.Queries, input CreateRecord, tunnel dbsqlc.Tunnel, routes []dbsqlc.TunnelRoute, now time.Time) error {
	snapshot, err := resourceConfigSnapshot(tunnel, routes)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(snapshot)
	_, err = queries.CreatePreviewTunnelConfigGeneration(ctx, dbsqlc.CreatePreviewTunnelConfigGenerationParams{
		TunnelID: tunnel.ID, Generation: tunnel.Generation, ContentHash: hash[:], Snapshot: snapshot,
		ActivationState: "pending", CreatedByActorID: input.ActorID, Now: now,
		RetainedUntil: now.Add(configGenerationRetention),
	})
	return translate(err)
}

// canonicalConfigSnapshot mirrors connectorprotocol's compact JSON hashing
// boundary. JSONB is a semantic storage type and may reorder object keys or
// add whitespace, so generation hashes must always describe these canonical
// bytes before they are persisted as bytea.
func canonicalConfigSnapshot(payload []byte, tunnelID string, generation uint64) ([]byte, error) {
	canonical, err := connectorprotocol.CanonicalConfigSnapshot(payload)
	if err != nil {
		return nil, fmt.Errorf("canonicalize tunnel configuration snapshot: %w", err)
	}
	// The producer validates as strictly as the machines and edges that will read the snapshot.
	if _, err := connectorprotocol.ParseConfigSnapshot(canonical, tunnelID, generation); err != nil {
		return nil, fmt.Errorf("tunnel configuration snapshot failed validation: %w", err)
	}
	return canonical, nil
}

func snapshotRoute(route dbsqlc.TunnelRoute) connectorprotocol.ConfigRoute {
	var pathPrefix *string
	if route.PathPrefix.Valid {
		value := route.PathPrefix.String
		pathPrefix = &value
	}
	var hostOverride *string
	if route.HostOverride.Valid {
		value := route.HostOverride.String
		hostOverride = &value
	}
	var serverName, mtlsReference *string
	if route.TlsServerName.Valid {
		value := route.TlsServerName.String
		serverName = &value
	}
	if route.MtlsCredentialReference.Valid {
		value := route.MtlsCredentialReference.String
		mtlsReference = &value
	}
	proxyProtocol := route.ProxyProtocol
	if proxyProtocol == "off" {
		proxyProtocol = ""
	}
	return connectorprotocol.ConfigRoute{
		ID: route.ID, Name: route.Name, Protocol: wireProtocol(route.Protocol), MatchType: wireMatchType(route.MatchType),
		MatchHostname: nullableStringValue(route.MatchHostname), WildcardSuffix: nullableStringValue(route.WildcardSuffix), PathPrefix: pathPrefix,
		OriginScheme: route.OriginScheme, OriginAddress: route.OriginAddress, PreserveHost: route.PreserveHost, HostOverride: hostOverride,
		TLSVerification: route.TlsVerification, TLSServerName: serverName, TLSCA: nullStringPointer(route.TlsCa), MTLSCredentialReference: mtlsReference,
		TLSPin: nullStringPointer(route.TlsPin), ConnectTimeoutMs: route.ConnectTimeoutMs, IdleTimeoutMs: route.IdleTimeoutMs, MaxConcurrentStreams: route.MaxConcurrentStreams,
		DesiredState: route.DesiredState, ProxyProtocol: proxyProtocol,
	}
}

// everyTeamKey makes inMachineTx lock every team's writers, not only the workspace's.
type everyTeamKey struct{}

// inMachineTx orders tunnel writes against attaches and checks authority after taking the
// team and machine fences. READ COMMITTED then lets assignment writes wait for an edge
// observation without replaying the whole tunnel mutation.
func (r *SQLRepository) inMachineTx(ctx context.Context, machine string, fn func(context.Context, *db.Tx) error) error {
	if machine != "" {
		unlock, err := endpoints.LockMachine(ctx, machine)
		if err != nil {
			return err
		}
		defer unlock()
	}
	return r.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, managed := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope); managed {
			if err := teams.Lock(ctx, tx); err != nil {
				return err
			}
		} else if scope, selected := workspace.FromContext(ctx); selected {
			if ctx.Value(everyTeamKey{}) != nil {
				scope.TeamID = ""
			}
			if err := teams.LockFor(ctx, tx, scope.TeamID); err != nil {
				return err
			}
		}
		if machine != "" {
			if _, err := tx.Exec(ctx, `SELECT id FROM user_machines WHERE id=$1 FOR NO KEY UPDATE`, machine); err != nil {
				return err
			}
		}
		return fn(ctx, tx)
	})
}

// tunnelMachine is the machine that hosts tunnelID, read before the transaction ("" for an unknown tunnel, which the
// transaction then reports).
func (r *SQLRepository) tunnelMachine(ctx context.Context, tunnelID string) (string, error) {
	var machine string
	err := r.db.SQL().QueryRowContext(ctx, `SELECT created_by_host_id FROM paperboat.tunnels WHERE id=$1`, tunnelID).Scan(&machine)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return machine, err
}

// addressMachine is tunnelMachine for the tunnel an incoming address hold of hostname moves.
func (r *SQLRepository) addressMachine(ctx context.Context, hostname string) (string, error) {
	var machine string
	err := r.db.SQL().QueryRowContext(ctx, `SELECT t.created_by_host_id FROM paperboat.tunnel_address_holds h JOIN paperboat.tunnels t ON t.id=h.tunnel_id
WHERE h.hostname=$1 AND h.kind='incoming'`, hostname).Scan(&machine)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return machine, err
}
