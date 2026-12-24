package recordings

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// ApplyReportTx updates the index from one machine report (already validated with Report.Validate) inside the
// audit backlog's transaction. Every step is idempotent, because the backlog may be uploaded again. Only the
// reporting machine's own rows change. A recording reported by a machine that has no entitled recording team (the team
// that owns it or that it is shared into) is not
// indexed (its audit event still is).
func ApplyReportTx(ctx context.Context, tx *db.Tx, machineID, event string, r recording.Report) error {
	switch event {
	case recording.KindStarted:
		var team, name string
		err := tx.QueryRow(ctx, `SELECT coalesce(paperboat.recording_team(m.id), $2 || m.user_id), m.alias FROM user_machines m LEFT JOIN teams t ON t.team_id = paperboat.recording_team(m.id)
 WHERE m.id = $1 AND (t.team_id IS NULL OR t.deleted_at IS NULL AND team_paid_entitled(t.team_id))`, machineID, personalPrefix).Scan(&team, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var startedBy *string
		if r.ActorAccountID != "" {
			startedBy = &r.ActorAccountID
		}
		kind := r.Kind
		if kind == "" {
			kind = recording.KindTerminal
		}
		_, err = tx.Exec(ctx, `INSERT INTO session_recordings(id, team_id, machine_id, machine_name, session_id, trigger, started_by, key_generation, accounts, started_at,
 kind, command_sealed, run_as, name_sealed, key_sealed)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NULLIF($13, ''), $14, $15) ON CONFLICT (id) DO NOTHING`,
			r.RecordingID, team, machineID, name, r.SessionID, r.Trigger, startedBy, r.KeyGeneration, nonNil(r.Accounts), r.StartedAt,
			kind, r.CommandSealed, r.RunAs, r.NameSealed, r.KeySealed)
		return err
	case recording.KindStopped:
		// Only an exec recording keeps an exit code, and only a terminal's title changes while it is recorded.
		_, err := tx.Exec(ctx, `UPDATE session_recordings SET state = 'ended', ended_at = $3, end_reason = $4, bytes = $5, segments = $6,
 accounts = ARRAY(SELECT DISTINCT a FROM unnest(accounts || $7::text[]) a ORDER BY a LIMIT 64),
 exit_code = CASE WHEN kind = 'exec' THEN coalesce($8, exit_code) END,
 command_sealed = CASE WHEN kind = 'exec' THEN command_sealed ELSE coalesce($9, command_sealed) END
 WHERE id = $1 AND machine_id = $2 AND state = 'recording'`, r.RecordingID, machineID, r.EndedAt, r.Reason, r.Bytes, r.Segments, nonNil(r.Accounts), r.ExitCode, r.CommandSealed)
		return err
	case recording.KindDeleted:
		if _, err := tx.Exec(ctx, `DELETE FROM recording_shares WHERE recording_id = $1 AND machine_id = $2`, r.RecordingID, machineID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE session_recordings SET state = 'deleted', deleted_at = now(),
 command_sealed = CASE WHEN archived_segments > 0 THEN command_sealed END, name_sealed = CASE WHEN archived_segments > 0 THEN name_sealed END WHERE id = $1 AND machine_id = $2 AND state <> 'deleted'`, r.RecordingID, machineID)
		return err
	}
	return recording.ErrInvalidReport
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
