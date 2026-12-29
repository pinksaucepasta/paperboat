package recordings

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/sessionname"
)

// recordsForTeam: machine m may hold recordings of team t, which owns it or, for a personal machine, has it shared.
const recordsForTeam = `(m.owner_team_id = t.team_id OR m.owner_team_id IS NULL AND EXISTS(SELECT 1 FROM team_resource_bindings b
  WHERE b.team_id = t.team_id AND b.resource_kind = 'machine' AND b.resource_id = m.id AND b.active))`

// ApplyReportTx updates the index from one machine report (already validated with Report.Validate) inside the
// audit backlog's transaction. Every step is idempotent, because the backlog may be uploaded again. Only the
// reporting machine's own rows change. A recording belongs to the workspace its session was opened in, which the machine
// reports and this checks: the machine's owner's personal one, or an entitled team that owns the machine or that it is
// shared into; and what the server itself knows of the terminal wins. Any other is not indexed (its audit event still is).
func ApplyReportTx(ctx context.Context, tx *db.Tx, machineID, event string, r recording.Report) error {
	switch event {
	case recording.KindStarted:
		kind := r.Kind
		if kind == "" {
			kind = recording.KindTerminal
		}
		var name string
		err := tx.QueryRow(ctx, `SELECT m.alias FROM user_machines m WHERE m.id = $1
 AND (m.owner_team_id IS NULL AND $2 = $3 || m.user_id OR EXISTS(SELECT 1 FROM teams t WHERE t.team_id = $2 AND t.deleted_at IS NULL AND team_paid_entitled(t.team_id) AND `+recordsForTeam+`))
 AND ($5 <> 'terminal' OR NOT EXISTS(SELECT 1 FROM user_machine_terminal_sessions s WHERE s.id = $4 AND s.user_machine_id = m.id
  AND coalesce(s.owner_team_id, $3 || m.user_id) <> $2 AND NOT ($6 AND s.owner_team_id IS NULL) /* registered later, when nobody said in which workspace */))`, machineID, r.TeamID, personalPrefix, r.SessionID, kind, sessionname.IsOfflineID(r.SessionID)).Scan(&name)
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
		_, err = tx.Exec(ctx, `INSERT INTO session_recordings(id, team_id, machine_id, machine_name, session_id, trigger, started_by, key_generation, accounts, started_at,
 kind, command_sealed, run_as, name_sealed, key_sealed)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NULLIF($13, ''), $14, $15) ON CONFLICT (id) DO NOTHING`,
			r.RecordingID, r.TeamID, machineID, name, r.SessionID, r.Trigger, startedBy, r.KeyGeneration, nonNil(r.Accounts), r.StartedAt,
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
