package planlimits

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// TunnelLimits is what a personal workspace's tunnels have to fit now.
type TunnelLimits struct {
	Account string
	Plan    Plan
	// Basis names what the limits come from: the plan, own edges, an operator's overrides. Fitted is the basis the tunnels
	// were last made to fit ("" never), Fitting the one they are being made to fit ("" none).
	Basis, Fitted, Fitting string

	own       bool
	overrides map[Kind]int64
}

// tunnelLimitsSQL reads the TunnelLimits of personal workspaces that have or had something Free does not include. $1 is an account.
//
// A workspace is left out while its answer is not final: Stripe tells about a renewal minutes after the paid period ended,
// and when the first payment of a period fails, the grace comes with that message. After a day without one, the plan is over.
const tunnelLimitsSQL = `SELECT w.user_id,b.pro,b.own,b.overrides,b.basis,coalesce(w.tunnel_basis,''),coalesce(w.tunnel_basis_next,'')
FROM billing_workspaces w CROSS JOIN LATERAL (
 SELECT *,CASE WHEN pro THEN 'pro' ELSE 'free' END||CASE WHEN own THEN ' own ' ELSE ' ' END||overrides::text AS basis FROM (
  SELECT coalesce(w.product_code LIKE 'pro-%' AND billing_workspace_paid_until(w)>now(),false) AS pro,
   coalesce(paperboat.workspace_edge_mode(w.user_id,NULL)='self-hosted-only',false) AS own,
   (SELECT coalesce(jsonb_object_agg(kind,amount),'{}') FROM (SELECT DISTINCT ON (kind) kind,amount FROM billing_workspace_grants
    WHERE workspace_id=w.id AND kind IN ('publications','raw_tunnels') AND ` + runningGrant + ` ORDER BY kind,created_at DESC) g) AS overrides) f) b
WHERE w.user_id IS NOT NULL AND w.team_id IS NULL
 AND (w.product_code LIKE 'pro-%' OR w.tunnel_basis IS NOT NULL OR b.overrides<>'{}')
 AND NOT coalesce(NOT b.pro AND w.provider_subscription_id IS NOT NULL AND NOT w.cancel_at_period_end
  AND (w.state IN ('active','trialing') AND w.period_end>now()-interval '1 day'
   OR w.state IN ('past_due','unpaid') AND w.renewal_grace_until IS NULL AND w.period_start>now()-interval '1 day'),false)`

func scanTunnelLimits(row pgx.Row) (l TunnelLimits, err error) {
	var pro bool
	err = row.Scan(&l.Account, &pro, &l.own, &l.overrides, &l.Basis, &l.Fitted, &l.Fitting)
	if l.Plan = Free; pro {
		l.Plan = Pro
	}
	return l, err
}

// accountsTunnel is a personal tunnel of the workspace w.
const accountsTunnel = ` AND t.account_id=w.user_id AND t.owner_team_id IS NULL`

// TunnelLimitsChanged is the next personal workspaces after an account whose tunnels were made to fit other limits, or not
// completely: Pro ended or came back, an operator's override did, or its traffic moved to or from its own edges. Also one that
// no longer fits: a machine that is offline makes room (countTunnels), and is back; or a tunnel the plan paused had ended when
// the others came back, and was extended.
func TunnelLimitsChanged(ctx context.Context, store *db.DB, after string, limit int) ([]TunnelLimits, error) {
	rows, err := store.Pool().Query(ctx, tunnelLimitsSQL+` AND w.user_id>$1
 AND (w.tunnel_basis IS DISTINCT FROM b.basis OR w.tunnel_basis_next IS NOT NULL
  OR CASE WHEN b.pro OR b.own THEN EXISTS(SELECT 1 FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id WHERE t.paused_by_plan AND `+standingTunnel+accountsTunnel+`)
   ELSE (SELECT count(*) FROM `+countTunnels+accountsTunnel+`)>coalesce((b.overrides->>'publications')::bigint,$3)
    OR (SELECT count(DISTINCT t.id) FROM `+countRawTunnels+accountsTunnel+`)>coalesce((b.overrides->>'raw_tunnels')::bigint,$4) END)
ORDER BY w.user_id LIMIT $2`, after, limit, limitFor(Publications, Free), rawTunnelLimit(Free, 0))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TunnelLimits, error) { return scanTunnelLimits(row) })
}

// LockTunnelLimitsTx reads the account's TunnelLimits and holds its tunnels' limit locks, so no tunnel is made or resumed
// until the transaction ends. ok is false for a workspace tunnelLimitsSQL leaves out. READ COMMITTED: what is read after the
// lock is current.
func LockTunnelLimitsTx(ctx context.Context, tx *db.Tx, account string) (l TunnelLimits, ok bool, err error) {
	if err := lockTx(ctx, tx, Scope{Account: account}, Publications, RawTunnels); err != nil {
		return l, false, err
	}
	l, err = scanTunnelLimits(tx.QueryRow(ctx, tunnelLimitsSQL+` AND w.user_id=$1`, account))
	if errors.Is(err, pgx.ErrNoRows) {
		return l, false, nil
	}
	return l, err == nil, err
}

// On is how many tunnels, and how many of them with public TCP or UDP ports, may run on a plan. Pro has no number here: what
// is paused ran on it.
func (l TunnelLimits) On(plan Plan) (all, raw int) {
	if l.own {
		return math.MaxInt32, math.MaxInt32
	}
	all, raw = limitFor(Publications, plan), rawTunnelLimit(plan, 0)
	if plan == Pro {
		all, raw = math.MaxInt32, math.MaxInt32
	}
	override, ok := l.overrides[Publications]
	all, _ = effective(override, ok, all)
	override, ok = l.overrides[RawTunnels]
	raw, _ = effective(override, ok, raw)
	return all, raw
}

// TunnelMove is one tunnel that has to change to fit the limits.
type TunnelMove struct {
	ID, Machine string
	// State is active for one the plan paused and has room for again, paused for one that is over.
	State string
	// Raw: it has a public TCP or UDP port.
	Raw bool
}

// TunnelMovesTx is what has to change for the account's tunnels to fit the plan; with only, for that tunnel. What runs goes
// before what the plan paused, and the oldest first. A tunnel a person paused is not looked at, nor one that ended. One whose
// machine is offline is, although it does not count now: it runs again with its machine. Only Free
// pauses. An on-demand tunnel is never paused: it ends when nobody uses it, and the next one is refused.
func (l TunnelLimits) TunnelMovesTx(ctx context.Context, tx *db.Tx, plan Plan, only string) ([]TunnelMove, error) {
	all, raw := l.On(plan)
	rows, err := tx.Query(ctx, `WITH mine AS (
 SELECT t.id,t.created_by_host_id,t.created_at,t.paused_by_plan AS paused,
  EXISTS(SELECT 1 FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.protocol IN ('tcp','udp') AND r.deleted_at IS NULL AND r.desired_state='active') AS raw,
  EXISTS(SELECT 1 FROM tunnel_leases l WHERE l.tunnel_id=t.id AND l.owner_session_kind='lazy_runtime') AS on_demand
 FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id
 WHERE t.account_id=$1 AND t.owner_team_id IS NULL AND (t.paused_by_plan OR t.desired_state='active') AND `+standingTunnel+`
), ports AS (
 SELECT *,raw AND row_number() OVER (PARTITION BY raw ORDER BY paused,created_at,id)>$3 AS too_many FROM mine
), placed AS (
 SELECT *,NOT too_many AND row_number() OVER (PARTITION BY too_many ORDER BY paused,created_at,id)<=$2 AS runs FROM ports
)
SELECT id,created_by_host_id,CASE WHEN runs THEN 'active' ELSE 'paused' END,raw FROM placed
WHERE runs=paused AND (runs OR $5 AND NOT on_demand) AND ($4='' OR id=$4) ORDER BY created_at,id`, l.Account, all, raw, only, plan == Free)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[TunnelMove])
}

// PausedTunnelsTx is how many tunnels of the account its plan pauses now; one that has ended starts no more.
func PausedTunnelsTx(ctx context.Context, tx *db.Tx, account string) (n int, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FROM tunnels t JOIN user_machines m ON m.id=t.created_by_host_id
 WHERE t.account_id=$1 AND t.owner_team_id IS NULL AND t.paused_by_plan AND `+standingTunnel, account).Scan(&n)
	return n, err
}
