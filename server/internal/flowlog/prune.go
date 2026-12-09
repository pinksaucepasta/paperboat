package flowlog

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// PruneBatch bounds one prune statement.
const PruneBatch = 500

// paidPersonal is the personal workspaces whose plan class is pro (audit_retention_class).
const paidPersonal = `(SELECT 'personal:'||w.user_id FROM billing_workspaces w WHERE w.team_id IS NULL AND w.user_id IS NOT NULL AND billing_workspace_paid_until(w)>now())`

// Prune deletes one bounded batch of flows past their workspace plan's window (a plan with flow logs off keeps none:
// its window is 0) and of hourly counters past the longest window, and reports how many flows it deleted.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	free, pro, team := s.cfg.FlowRetentionFree.Seconds(), s.cfg.FlowRetentionPro.Seconds(), s.cfg.FlowRetentionTeam.Seconds()
	var deleted int64
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		for _, step := range []struct {
			where  string
			cutoff float64
		}{
			{`workspace_id LIKE 'team:%'`, team},
			{`workspace_id LIKE 'personal:%' AND workspace_id IN ` + paidPersonal, pro},
			{`workspace_id LIKE 'personal:%' AND workspace_id NOT IN ` + paidPersonal, free},
		} {
			tag, err := tx.Exec(ctx, `DELETE FROM flow_events WHERE id IN (SELECT id FROM flow_events WHERE coalesce(ended_at,last_seen)<now()-make_interval(secs=>$1) AND `+step.where+`
 ORDER BY coalesce(ended_at,last_seen) LIMIT $2 FOR UPDATE SKIP LOCKED)`, step.cutoff, PruneBatch)
			if err != nil {
				return err
			}
			deleted += tag.RowsAffected()
		}
		_, err := tx.Exec(ctx, `DELETE FROM flow_ingest_hours WHERE ctid=ANY(ARRAY(SELECT ctid FROM flow_ingest_hours WHERE hour<now()-make_interval(secs=>$1) LIMIT $2 FOR UPDATE SKIP LOCKED))`, max(free, pro, team, 86400), PruneBatch)
		return err
	})
	return deleted, err
}
