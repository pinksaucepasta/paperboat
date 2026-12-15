package usermachines

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// TerminalStateObservation is one session's lifecycle state, as the host reports it in its runtime observation.
type TerminalStateObservation struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Generation is the session's process generation (a restart starts a new one); 0 before the host has one.
	Generation uint64 `json:"generation"`
}

var ErrTerminalStatesInvalid = errors.New("terminal session states are invalid")

// maxTerminalStateObservations bounds one report; a host runs far fewer sessions.
const maxTerminalStateObservations = 1024

// hostTerminalStates are the host's session states (session/state.go); a session being deleted is still listed.
var hostTerminalStates = []string{"creating", "running", "exited", "restarting", "closing", "closed", "deleted"}

// RecordTerminalStates stores the signed host's report of its own sessions, so lists show them without an edge
// probe. Only that machine's sessions change. A session someone closed (desired_state) is never reopened by a live
// report; one the server presumed gone that the host still runs shows running again. An unchanged state is rewritten
// at most every 5 minutes, which keeps it confirmed (lists trust a report for 15 minutes) without a write per heartbeat.
func (s *Service) RecordTerminalStates(ctx context.Context, environment, machine string, in []TerminalStateObservation) error {
	if len(in) > maxTerminalStateObservations {
		return ErrTerminalStatesInvalid
	}
	ids, states, generations := make([]string, 0, len(in)), make([]string, 0, len(in)), make([]int64, 0, len(in))
	for _, o := range in {
		if !terminalJoinID.MatchString(o.ID) || !slices.Contains(hostTerminalStates, o.State) || o.Generation > math.MaxInt64 {
			return ErrTerminalStatesInvalid
		}
		ids, states, generations = append(ids, o.ID), append(states, o.State), append(generations, int64(o.Generation))
	}
	if len(ids) == 0 {
		return nil
	}
	closedReason := strings.ReplaceAll(terminalSnapshotClosedReasonSQL, "$2", "o.state")
	// A session the host has is created: its pending create is settled (a native client's create-or-get started it).
	_, err := s.db.Pool().Exec(ctx, `WITH created AS (UPDATE user_machine_terminal_session_operations SET state='applied',completed_at=now(),updated_at=now(),last_error=NULL
 WHERE terminal_session_id=ANY($3::text[]) AND user_machine_id=$2 AND operation='create' AND state='pending'
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL))
 UPDATE user_machine_terminal_sessions s SET runtime_state=o.state,
 closed_at=CASE WHEN o.state IN ('closed','exited','deleted') THEN coalesce(s.closed_at,now()) ELSE NULL END,
 closed_reason=`+closedReason+`,runtime_generation=nullif(o.generation,0),last_runtime_sync_at=now(),updated_at=now()
 FROM unnest($3::text[],$4::text[],$5::bigint[]) AS o(id,state,generation)
 WHERE s.id=o.id AND s.user_machine_id=$2 AND s.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (s.desired_state='open' OR o.state IN ('closed','exited','deleted'))
 AND o.generation >= coalesce(s.runtime_generation,0)
 AND (s.runtime_state IS DISTINCT FROM o.state OR s.runtime_generation IS DISTINCT FROM nullif(o.generation,0)
  OR s.last_runtime_sync_at IS NULL OR s.last_runtime_sync_at < now()-interval '5 minutes')`,
		environment, machine, ids, states, generations)
	if err != nil {
		return err
	}
	// After the new generation is stored, so a share granted meanwhile binds it rather than the one ended here.
	return s.endRestartedTerminalShares(ctx, environment, machine, ids, generations)
}

// restartedShares selects the active team shares ($5 narrows to one team) of this machine's sessions that the host
// reports at another process generation than they were shared at.
const restartedShares = ` FROM team_resource_bindings b
 JOIN unnest($3::text[],$4::bigint[]) AS o(id,generation) ON b.resource_id=o.id
 JOIN user_machine_terminal_sessions s ON s.id=o.id AND s.user_machine_id=$2
 JOIN user_machines m ON m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL
 WHERE b.resource_kind='terminal_session' AND b.active AND o.generation>0 AND b.terminal_process_generation<o.generation`

// endRestartedTerminalShares ends a share whose process restarted: the grant covered the process it was made for,
// not its successor (the host also refuses an attach at another generation). Each team's write lock is taken first.
func (s *Service) endRestartedTerminalShares(ctx context.Context, environment, machine string, ids []string, generations []int64) error {
	rows, err := s.db.Pool().Query(ctx, `SELECT DISTINCT b.team_id`+restartedShares, environment, machine, ids, generations)
	if err != nil {
		return err
	}
	teamIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, team := range teamIDs {
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE (team_id,resource_kind,resource_id) IN (SELECT b.team_id,b.resource_kind,b.resource_id`+restartedShares+` AND b.team_id=$5)`, environment, machine, ids, generations, team)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
