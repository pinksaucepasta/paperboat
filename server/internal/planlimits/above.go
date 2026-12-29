package planlimits

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// Traffic is the plan's included traffic, for Above.
const Traffic Kind = "traffic"

// workspaceOf is the workspace of a row owned by a team or an account.
const workspaceOf = `CASE WHEN owner_team_id IS NOT NULL THEN 'team:'||owner_team_id ELSE 'personal:'||account_id END`

// everyone is each counted thing (id) with its workspace (ws).
var everyone = map[Kind]string{
	Machines:         `SELECT id,CASE WHEN owner_team_id IS NOT NULL THEN 'team:'||owner_team_id ELSE 'personal:'||user_id END AS ws FROM live_user_machines WHERE owner_team_id IS NOT NULL OR seat_state='occupied'`,
	Publications:     `SELECT id,` + workspaceOf + ` AS ws FROM (SELECT t.id||'/'||name AS id,t.owner_team_id,t.account_id FROM (SELECT t.*,generate_series(1,` + tunnelWeight + `) AS name FROM ` + countTunnels + `) t) o`,
	RawTunnels:       `SELECT id,` + workspaceOf + ` AS ws FROM (SELECT t.id,t.owner_team_id,t.account_id FROM ` + countRawTunnels + `) o`,
	BrowserTerminals: `SELECT resource_id AS id,workspace_id AS ws FROM ` + countTerminals,
}

// Above counts the workspaces of the plan that use more now than set allows: what they have keeps working, a new one is refused.
// One an operator gave its own limit, or one on its own edges, does not count. Traffic is what they used this month.
func Above(ctx context.Context, tx *db.Tx, plan Plan, set limits.PlanSet) (map[Kind]int64, error) {
	above := map[Kind]int64{}
	for kind, limit := range map[Kind]int{Machines: set.Machines, Publications: set.Publications, RawTunnels: set.RawTunnels, BrowserTerminals: set.BrowserTerminals} {
		var n int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT ws,count(DISTINCT id) AS n FROM (`+everyone[kind]+`) o GROUP BY ws HAVING count(DISTINCT id)>$2) used
 WHERE $1=CASE WHEN starts_with(ws,'team:') THEN 'team' WHEN EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.id=ws AND w.product_code LIKE 'pro-%' AND billing_workspace_paid_until(w)>now()) THEN 'pro' ELSE 'free' END
 AND n>$2*CASE WHEN $3='raw_tunnels' AND starts_with(ws,'team:') THEN coalesce((SELECT amount FROM billing_workspace_grants WHERE workspace_id=ws AND kind='seats' AND `+runningGrant+` ORDER BY created_at DESC LIMIT 1),
  (SELECT w.quantity FROM billing_workspaces w WHERE w.id=ws AND team_paid_entitled(w.team_id)),0) ELSE 1 END
 AND NOT EXISTS(SELECT 1 FROM billing_workspace_grants WHERE workspace_id=ws AND kind=$3 AND `+runningGrant+`)
 AND ($3 NOT IN ('publications','raw_tunnels') OR workspace_edge_mode(CASE WHEN starts_with(ws,'team:') THEN '' ELSE substr(ws,10) END,CASE WHEN starts_with(ws,'team:') THEN substr(ws,6) END)<>'self-hosted-only')`,
			string(plan), limit, string(kind)).Scan(&n); err != nil {
			return nil, err
		}
		above[kind] = n
	}
	var n int64
	err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT p.workspace_id,sum(u.observed_bytes) AS used,max(p.included_bytes/greatest(p.seat_bytes,1)) AS seats
 FROM billing_workspace_usage_periods p JOIN billing_workspace_usage_periods u ON u.workspace_id=p.workspace_id AND u.paid=p.paid AND coalesce(u.budget_start,u.period_start)=coalesce(p.budget_start,p.period_start)
 WHERE p.period_start<=now() AND p.period_end>now() AND $1=CASE WHEN NOT p.paid THEN 'free' WHEN starts_with(p.workspace_id,'team:') THEN 'team' ELSE 'pro' END
 GROUP BY p.workspace_id) t WHERE used>$2*CASE WHEN $1='team' THEN greatest(seats,1) ELSE 1 END`, string(plan), set.TrafficBytes).Scan(&n)
	above[Traffic] = n
	return above, err
}
