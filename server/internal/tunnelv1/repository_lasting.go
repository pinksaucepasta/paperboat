package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	// ErrTemporary refuses a change only a lasting tunnel takes: a temporary one has one route and lives with its lease.
	ErrTemporary = errors.New("this tunnel is temporary")
	// ErrTemporaryEnded: the tunnel ended, or somebody made it lasting already.
	ErrTemporaryEnded = errors.New("the temporary tunnel has ended")
	// ErrCannotLast: its target or kind only exists while its command runs.
	ErrCannotLast = errors.New("this tunnel cannot be made permanent")
	// ErrLastingOwnerOnly: the tunnel belongs to the account that shared it, so only that account keeps it.
	ErrLastingOwnerOnly = errors.New("only the person who shared this tunnel can make it permanent")
)

// LastingRecord makes a temporary tunnel lasting. An empty Name takes the first label of the address.
type LastingRecord struct {
	OperationID, AuditEventID, TunnelID string
	Name                                string
	IdempotencyKey                      string
	RequestHash                         [sha256.Size]byte
	// Account asks and must own the tunnel; ActorID and AuditActorID are recorded.
	Account, ActorID, AuditActorID, ActorType string
	RequestID, CorrelationID, SourceMachineID string
}

type temporaryTunnel struct {
	account, team, machine, scheme, endpoint string
	lazy, limited, live                      bool
}

// temporaryTunnelSQL reads a temporary tunnel the account may manage. limited: it lists people who may open it.
const temporaryTunnelSQL = `SELECT t.account_id,coalesce(t.owner_team_id,''),t.created_by_host_id,r.origin_scheme,t.stable_endpoint,l.owner_session_kind='lazy_runtime',
 EXISTS(SELECT 1 FROM browser_viewer_policies v WHERE v.resource_kind='tunnel' AND v.resource_id=t.id AND v.audience<>'owner'),
 l.converted_at IS NULL AND l.end_reason IS NULL AND l.lease_deadline>now() AND (t.expires_at IS NULL OR t.expires_at>now())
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
	err := row.Scan(&t.account, &t.team, &t.machine, &t.scheme, &t.endpoint, &t.lazy, &t.limited, &t.live)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, translate(err)
}

// MakeLasting takes the time limit off a temporary tunnel. It keeps its id, address, access, allowed people, IP rules,
// domains and team shares, and passes the checks of creating a lasting tunnel in the one transaction that changes
// anything. Its lease keeps the temporary route up until every edge serves the lasting one (SettleLasting).
func (r *SQLRepository) MakeLasting(ctx context.Context, input LastingRecord) (MutationRecord, error) {
	found, err := scanTemporary(r.db.Pool().QueryRow(ctx, temporaryTunnelSQL, input.Account, input.TunnelID))
	if err != nil {
		return MutationRecord{}, err
	}
	// A team's API token sees a Personal tunnel shared with the team, and makes nothing in Personal.
	if pin, pinned := workspace.Pinned(ctx); pinned && pin.TeamID != found.team {
		return MutationRecord{}, ErrNotFound
	}
	scope := workspace.Scope{ID: "personal"}
	if found.team != "" {
		scope = workspace.Scope{ID: found.team, TeamID: found.team}
	}
	ctx = workspace.WithContext(ctx, scope)
	var result MutationRecord
	err = r.inMachineTx(ctx, found.machine, func(ctx context.Context, tx *db.Tx) error {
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
		ID: input.OperationID, AccountID: input.Account, IdempotencyKey: input.IdempotencyKey,
		RequestHash: input.RequestHash, OperationType: "tunnel.patch", CorrelationID: input.CorrelationID,
	})
	if err != nil {
		return MutationRecord{}, err
	}
	if replayed {
		if operation.ResourceID.String != input.TunnelID {
			return MutationRecord{}, ErrIdempotencyConflict
		}
		tunnel, err := queries.GetPreviewTunnel(ctx, dbsqlc.GetPreviewTunnelParams{ID: input.TunnelID, AccountID: input.Account})
		return MutationRecord{Tunnel: tunnel, Operation: operation, Replayed: true, Changed: true}, translate(err)
	}
	current, err := scanTemporary(tx.QueryRow(ctx, temporaryTunnelSQL+`FOR UPDATE OF l`, input.Account, input.TunnelID))
	if err != nil {
		return MutationRecord{}, err
	}
	if err := current.canLast(input.Account); err != nil {
		return MutationRecord{}, err
	}
	// The lease ended with the time limit, so it gets the time its machine needs to renew it (every minute).
	if _, err := tx.Exec(ctx, `UPDATE tunnel_leases SET converted_at=$2,converted_xid=pg_current_xact_id()::text::bigint,
lease_deadline=GREATEST(lease_deadline,now()+interval '5 minutes') WHERE tunnel_id=$1`, input.TunnelID, now); err != nil {
		return MutationRecord{}, translate(err)
	}
	tunnel, err := queries.MakeTunnelLastingV1(ctx, dbsqlc.MakeTunnelLastingV1Params{ID: input.TunnelID, Name: input.Name, Now: now})
	if err != nil {
		return MutationRecord{}, translate(err)
	}
	if err := authorizeHostTx(ctx, tx, input.Account, tunnel.CreatedByHostID, tunnel.AccessMode); err != nil {
		return MutationRecord{}, err
	}
	if err := createConfigGeneration(ctx, queries, tunnel, input.ActorID, now); err != nil {
		return MutationRecord{}, err
	}
	if err := syncEngine(ctx, tx, tunnel); err != nil {
		return MutationRecord{}, err
	}
	if err := insertAudit(ctx, queries, input.AuditEventID, input.Account, auditActorID(input.ActorID, input.AuditActorID), input.ActorType,
		"tunnel.updated", "update", "changed", tunnel.ID, input.IdempotencyKey, input.RequestID, input.CorrelationID, input.SourceMachineID, now,
		map[string]any{"generation": tunnel.Generation, "desired_state": tunnel.DesiredState, "permanent": true}); err != nil {
		return MutationRecord{}, err
	}
	operation, err = advanceOperation(ctx, queries, operation.ID, tunnel.ID, "connecting", 40, now)
	return MutationRecord{Tunnel: tunnel, Operation: operation, Changed: true}, err
}

// refuseTemporaryTx fails for a tunnel that lives with its lease. It takes the lease row, so a tunnel made lasting at the
// same moment is judged by what it is afterwards.
func refuseTemporaryTx(ctx context.Context, tx *db.Tx, accountID, tunnelID string) error {
	var temporary bool
	err := tx.QueryRow(ctx, `SELECT l.converted_at IS NULL FROM tunnel_leases l JOIN tunnels t ON t.id=l.tunnel_id
WHERE l.tunnel_id=$1 AND t.account_id=$2 FOR UPDATE OF l`, tunnelID, accountID).Scan(&temporary)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil && temporary {
		return ErrTemporary
	}
	return translate(err)
}

// lastingDrain is how long streams already open on the temporary route may go on after every edge serves the lasting one
// (new requests go to that).
const lastingDrain = 15 * time.Minute

// SettleLasting ends the temporary routes whose tunnel every edge serves, after lastingDrain for the streams still open on
// them. One whose machine goes away, or whose tunnel changes, ends without this (its lease; migration 834).
func (r *SQLRepository) SettleLasting(ctx context.Context, now time.Time) error {
	if _, err := r.db.Pool().Exec(ctx, `UPDATE paperboat.tunnel_leases l SET serves_until=$1::timestamptz+make_interval(secs=>$2)
WHERE l.converted_at IS NOT NULL AND l.serves_until IS NULL
 AND (SELECT bool_and(paperboat.endpoint_route_ready(er.id,$1,true)) FROM paperboat.tunnel_routes tr JOIN paperboat.endpoint_routes er ON er.tunnel_route_id=tr.id
  WHERE tr.tunnel_id=l.tunnel_id AND tr.desired_state='active' AND tr.deleted_at IS NULL)`, now, lastingDrain.Seconds()); err != nil {
		return translate(err)
	}
	_, err := r.db.Pool().Exec(ctx, `SELECT paperboat.end_converted_tunnel_lease(tunnel_id) FROM paperboat.tunnel_leases
WHERE converted_at IS NOT NULL AND (serves_until<=$1 OR lease_deadline<=$1)`, now)
	return translate(err)
}
