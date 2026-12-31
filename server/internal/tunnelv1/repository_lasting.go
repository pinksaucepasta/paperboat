package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	// ErrTemporary refuses a change only a lasting tunnel takes: a temporary one has one route and lives with its lease.
	ErrTemporary = errors.New("this tunnel is temporary")
	// ErrTeamAccessWithoutTeam refuses access mode team for a tunnel no team has: its link would open for nobody.
	ErrTeamAccessWithoutTeam = errors.New("this tunnel is in no team")
	// ErrTemporaryEnded: the tunnel ended.
	ErrTemporaryEnded = tunnelstore.ErrTunnelLeaseTerminal
	// ErrCannotLast: its target or kind only exists while its command runs.
	ErrCannotLast = errors.New("this tunnel cannot be made permanent")
	// ErrLastingOwnerOnly: the tunnel belongs to the account that shared it, so only that account keeps it. One on a machine its
	// team owns is the team's: whoever manages it there may.
	ErrLastingOwnerOnly = errors.New("only the person who shared this tunnel can make it permanent")
)

// LastingRecord makes a temporary tunnel lasting. An empty Name takes the first label of the address.
type LastingRecord struct {
	OperationID, AuditEventID, TunnelID string
	Name                                string
	IdempotencyKey                      string
	RequestHash                         [sha256.Size]byte
	// Account asks and must own the tunnel; ActorID and AuditActorID are recorded. Owner is the account the tunnel is stored
	// under (MakeLasting reads it).
	Account, Owner, ActorID, AuditActorID, ActorType string
	RequestID, CorrelationID, SourceMachineID        string
}

type temporaryTunnel struct {
	account, scheme     string
	lazy, limited, live bool
}

// temporaryTunnelSQL reads a temporary tunnel the account may manage. limited: it lists people who may open it.
const temporaryTunnelSQL = `SELECT t.account_id,r.origin_scheme,l.owner_session_kind='lazy_runtime',
 EXISTS(SELECT 1 FROM browser_viewer_policies v WHERE v.resource_kind='tunnel' AND v.resource_id=t.id AND v.audience<>'owner'),
 l.end_reason IS NULL AND l.lease_deadline>now() AND (t.expires_at IS NULL OR t.expires_at>now())
FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id JOIN tunnel_routes r ON r.id='rte_'||t.id||'_default'
WHERE l.tunnel_id=$2 AND tunnel_management_allowed($1,t.id) `

func (t temporaryTunnel) canLast(account string) error {
	switch {
	case t.account != account:
		return ErrLastingOwnerOnly
	// A shared file always ends with its command, and a private TCP tunnel has no list of people: dropping this one's
	// would let more people in.
	case t.lazy || t.scheme == "file" || t.scheme == "tcp" && t.limited:
		return ErrCannotLast
	case !t.live:
		return ErrTemporaryEnded
	}
	return nil
}

func scanTemporary(row pgx.Row) (temporaryTunnel, error) {
	var t temporaryTunnel
	err := row.Scan(&t.account, &t.scheme, &t.lazy, &t.limited, &t.live)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, translate(err)
}

// MakeLasting takes the time limit off a temporary tunnel. It keeps its id, address, access, allowed people, IP rules,
// domains and team shares, and passes the checks of creating a lasting tunnel in the one transaction that ends
// its lease.
func (r *SQLRepository) MakeLasting(ctx context.Context, input LastingRecord) (MutationRecord, error) {
	// Whether it is still temporary is asked in the transaction: the same request again finds it lasting and gets its answer.
	var team, machine string
	err := r.db.Pool().QueryRow(ctx, `SELECT coalesce(t.owner_team_id,''),coalesce(t.created_by_host_id,''),
 CASE WHEN EXISTS(SELECT 1 FROM user_machines m WHERE m.id=t.created_by_host_id AND m.owner_team_id=t.owner_team_id) THEN t.account_id ELSE $1 END FROM tunnels t
WHERE t.id=$2 AND (t.deleted_at IS NULL OR EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=t.id)) AND tunnel_management_allowed($1,t.id)`,
		input.Account, input.TunnelID).Scan(&team, &machine, &input.Owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return MutationRecord{}, ErrNotFound
	}
	if err != nil {
		return MutationRecord{}, translate(err)
	}
	// A team's API token sees a Personal tunnel shared with the team, and makes nothing in Personal.
	if pin, pinned := workspace.Pinned(ctx); pinned && pin.TeamID != team {
		return MutationRecord{}, ErrNotFound
	}
	scope := workspace.Scope{ID: "personal"}
	if team != "" {
		scope = workspace.Scope{ID: team, TeamID: team}
	}
	ctx = workspace.WithContext(ctx, scope)
	var result MutationRecord
	err = r.inMachineTx(ctx, machine, func(ctx context.Context, tx *db.Tx) error {
		result, err = makeLastingTx(ctx, tx, input, r.now().UTC())
		return err
	})
	if err != nil {
		return MutationRecord{}, err
	}
	rows := []dbsqlc.Tunnel{result.Tunnel}
	err = r.decoratePublicEndpoints(ctx, rows)
	result.Tunnel = rows[0]
	return result, err
}

func makeLastingTx(ctx context.Context, tx *db.Tx, input LastingRecord, now time.Time) (MutationRecord, error) {
	queries := tx.Queries()
	operation, replayed, err := beginOperation(ctx, queries, operationInput{
		ID: input.OperationID, AccountID: input.Owner, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash, OperationType: "tunnel.patch", CorrelationID: input.CorrelationID,
	})
	if err != nil {
		return MutationRecord{}, err
	}
	if replayed {
		if operation.ResourceID.String != input.TunnelID {
			return MutationRecord{}, ErrIdempotencyConflict
		}
		tunnel, err := queries.GetTunnel(ctx, dbsqlc.GetTunnelParams{ID: input.TunnelID, AccountID: input.Owner})
		return MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true, Changed: true}, translate(err)
	}
	current, err := scanTemporary(tx.QueryRow(ctx, temporaryTunnelSQL+`FOR UPDATE OF l`, input.Account, input.TunnelID))
	if errors.Is(err, ErrNotFound) {
		return MutationRecord{}, ErrTemporaryEnded // it is lasting already
	}
	if err != nil {
		return MutationRecord{}, err
	}
	if err := current.canLast(input.Owner); err != nil {
		return MutationRecord{}, err
	}
	if err := servicesStandTx(ctx, tx, input.TunnelID, ""); err != nil {
		return MutationRecord{}, err
	}
	// Nothing else about the tunnel changes: its route and edges go on serving, and open streams stay.
	if _, err := tx.Exec(ctx, `DELETE FROM tunnel_leases WHERE tunnel_id=$1`, input.TunnelID); err != nil {
		return MutationRecord{}, translate(err)
	}
	tunnel, err := queries.MakeTunnelLastingV1(ctx, dbsqlc.MakeTunnelLastingV1Params{ID: input.TunnelID, Name: input.Name, Now: now})
	if err != nil {
		return MutationRecord{}, translate(err)
	}
	if err := authorizeHostTx(ctx, tx, input.Account, tunnel.CreatedByHostID, tunnel.AccessMode); err != nil {
		return MutationRecord{}, err
	}
	if err := createResourceConfigGeneration(ctx, queries, tunnel, input.ActorID, now); err != nil {
		return MutationRecord{}, err
	}
	if err := syncEngine(ctx, tx, tunnel); err != nil {
		return MutationRecord{}, err
	}
	if err := insertAudit(ctx, queries, input.AuditEventID, input.Owner, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
		"tunnel.updated", "update", "changed", tunnel.ID, input.IdempotencyKey, input.RequestID, input.CorrelationID, input.SourceMachineID, now,
		map[string]any{"generation": tunnel.Generation, "desired_state": tunnel.DesiredState, "permanent": true}); err != nil {
		return MutationRecord{}, err
	}
	if tunnel.DesiredState == DesiredPaused { // no edge serves it, so nothing is left to wait for
		operation, err = completeOperation(ctx, queries, operation.ID, tunnel.ID, "ready", "changed", now)
	} else {
		operation, err = advanceOperation(ctx, queries, operation.ID, tunnel.ID, "connecting", 40, now)
	}
	return MutationRecord{Tunnel: tunnel, Operation: operation, Changed: true}, err
}

// refuseTemporaryTx fails for a tunnel that lives with its lease. It takes the lease row, so a tunnel made lasting at the
// same moment is judged by what it is afterwards.
func refuseTemporaryTx(ctx context.Context, tx *db.Tx, accountID, tunnelID string) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT l.tunnel_id FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id
WHERE l.tunnel_id=$1 AND t.account_id=$2 FOR UPDATE OF l`, tunnelID, accountID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return translate(err)
	}
	return ErrTemporary
}

// AccessChoices is what the account may change who can open the tunnel to.
func (r *SQLRepository) AccessChoices(ctx context.Context, accountID, tunnelID string) ([]string, error) {
	choices, _, err := tunnelstore.AccessChoices(ctx, r.db.Pool(), accountID, tunnelID, accessrights.Person(ctx))
	return choices, err
}

// authorizeAccessTx allows a new access mode: AccessChoices decides who may give it, and opening a tunnel to more people
// passes the checks of creating one, since its machine may have changed hands. An on-demand tunnel takes its access from
// its policy.
func authorizeAccessTx(ctx context.Context, tx *db.Tx, tunnel dbsqlc.Tunnel, mode string) error {
	var lazy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tunnel_leases WHERE tunnel_id=$1 AND owner_session_kind='lazy_runtime')`, tunnel.ID).Scan(&lazy); err != nil {
		return translate(err)
	}
	if lazy {
		return ErrTemporary
	}
	scope, managed := ctx.Value(tunnelManagementKey{}).(tunnelManagementScope)
	if !managed {
		scope.actor = tunnel.AccountID
	}
	choices, notTeam, err := tunnelstore.AccessChoices(ctx, tx, scope.actor, tunnel.ID, scope.host == "" && accessrights.Person(ctx))
	if err != nil {
		return translate(err)
	}
	if mode == AccessTeam && notTeam != nil {
		return notTeam
	}
	if mode == AccessTeam && !tunnel.OwnerTeamID.Valid {
		var attached bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_resource_bindings WHERE resource_kind='tunnel' AND resource_id=$1 AND active)`, tunnel.ID).Scan(&attached); err != nil {
			return translate(err)
		}
		if !attached {
			return ErrTeamAccessWithoutTeam
		}
	}
	if !slices.Contains(choices, mode) {
		return ErrMachinePublicationDenied
	}
	if mode == AccessPrivate {
		return nil
	}
	if mode == AccessTeam && tunnel.OwnerTeamID.Valid { // records who passed without single sign-on
		if err := teams.SSOGuardTx(ctx, tx, tunnel.OwnerTeamID.String, scope.actor); err != nil {
			return err
		}
	}
	if !slices.Contains(choices, AccessPublic) {
		return nil // a team's machine: managing its tunnels is the right, not the maker's right to the machine
	}
	return authorizeHostTx(ctx, tx, scope.actor, tunnel.CreatedByHostID, mode)
}
