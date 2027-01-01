package activity

import (
	"context"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/logdays"
)

// PruneBatch bounds one prune transaction.
const PruneBatch = 500

// trimBatch bounds the chunks one prune transaction rewrites, trimAfter is how long an expired event may stay in one: reads
// leave it out at once, and a chunk that spans a week is rewritten once a day instead of every minute.
const (
	trimBatch = 50
	trimAfter = 24 * time.Hour
)

// Pack moves events past audit.PackAfter into compressed chunks, one workspace a call, and reports how many it moved.
func (s *Service) Pack(ctx context.Context) (int64, error) { return audit.Pack(ctx, s.db) }

// Prune deletes one bounded batch of events past their workspace plan's retention, whole chunks of them included, and
// reports how many rows and chunks it deleted. It is the only deleter: the database refuses any other deletion and any
// deletion of an event younger than the shortest retention (reject_audit_event_mutation, reject_audit_chunk_mutation).
func (s *Service) Prune(ctx context.Context) (int64, error) {
	var deleted int64
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		deleted = 0
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now() FROM set_config('paperboat.audit_prune','on',true)`).Scan(&now); err != nil {
			return err
		}
		cfg, err := logdays.Current(ctx, tx, s.cfg)
		if err != nil {
			return err
		}
		// Everything past the longest retention; then personal workspaces past Pro's; then personal workspaces on Free past
		// Free's. The last is audit_retention_class()='free' as a set: the function ran once per paid event on every prune.
		for _, step := range []struct {
			workspaces string
			retention  time.Duration
		}{
			{`true`, cfg.AuditRetentionTeam},
			{`{workspace} LIKE 'personal:%'`, cfg.AuditRetentionPro},
			{`{workspace} LIKE 'personal:%' AND {workspace} NOT IN (SELECT 'personal:'||w.user_id FROM billing_workspaces w WHERE w.team_id IS NULL AND w.user_id IS NOT NULL
  AND billing_workspace_paid_until(w)>now())`, cfg.AuditRetentionFree},
		} {
			cutoff := now.Add(-step.retention)
			for _, query := range []string{
				`DELETE FROM audit_events WHERE cursor_sequence IN (SELECT cursor_sequence FROM audit_events WHERE created_at<$1 AND ` +
					strings.ReplaceAll(step.workspaces, "{workspace}", "activity_workspace_id") + ` ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED)`,
				`DELETE FROM audit_chunks WHERE id IN (SELECT id FROM audit_chunks WHERE first_at<$1 AND last_at<$1 AND ` +
					strings.ReplaceAll(step.workspaces, "{workspace}", "workspace_id") + ` ORDER BY first_at LIMIT $2 FOR UPDATE SKIP LOCKED)`,
			} {
				tag, err := tx.Exec(ctx, query, cutoff, PruneBatch)
				if err != nil {
					return err
				}
				deleted += tag.RowsAffected()
			}
			if _, err := audit.RewriteChunksTx(ctx, tx, func(e *audit.Row) bool { return !e.CreatedAt.Before(cutoff) },
				`first_at<$1 AND last_at>=$2 AND `+strings.ReplaceAll(step.workspaces, "{workspace}", "workspace_id")+` ORDER BY first_at LIMIT $3`,
				cutoff.Add(-trimAfter), cutoff, trimBatch); err != nil {
				return err
			}
		}
		return nil
	})
	return deleted, err
}
