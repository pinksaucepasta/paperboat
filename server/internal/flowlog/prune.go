package flowlog

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
)

// PruneBatch bounds one prune statement.
const PruneBatch = 500

// paidPersonal is the personal workspaces whose plan class is pro (audit_retention_class).
const paidPersonal = `(SELECT 'personal:'||w.user_id FROM billing_workspaces w WHERE w.team_id IS NULL AND w.user_id IS NOT NULL AND billing_workspace_paid_until(w)>now())`

// Prune deletes one bounded batch of flows past their workspace plan's window (a plan with flow logs off keeps none:
// its window is 0) and of hourly counters past the longest window, closes the server's refusal rows whose hour is over,
// and reports the larger of the flows it deleted and closed: a full batch means there may be more.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	var deleted, closed int64
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		cfg, err := logdays.Current(ctx, tx, s.cfg)
		if err != nil {
			return err
		}
		free, pro, team := cfg.FlowRetentionFree.Seconds(), cfg.FlowRetentionPro.Seconds(), cfg.FlowRetentionTeam.Seconds()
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
		// A minute after the hour, so a try counted at its very end is in (RecordDenied keys its row by the hour).
		tag, err := tx.Exec(ctx, `UPDATE flow_events SET final_sequence=nextval('flow_events_final_sequence'),finalized_at=clock_timestamp() WHERE id IN (SELECT id FROM flow_events
 WHERE final_sequence IS NULL AND path_mode='server' AND started_at<$1 LIMIT $2 FOR UPDATE SKIP LOCKED)`, s.now().Add(-time.Minute).Truncate(time.Hour), PruneBatch)
		if err != nil {
			return err
		}
		closed = tag.RowsAffected()
		_, err = tx.Exec(ctx, `DELETE FROM flow_ingest_hours WHERE ctid=ANY(ARRAY(SELECT ctid FROM flow_ingest_hours WHERE hour<now()-make_interval(secs=>$1) LIMIT $2 FOR UPDATE SKIP LOCKED))`, max(free, pro, team, 86400), PruneBatch)
		return err
	})
	return max(deleted, closed), err
}
