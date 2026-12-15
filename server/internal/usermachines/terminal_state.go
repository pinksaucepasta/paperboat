package usermachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// TerminalStateObservation is one session's lifecycle state, as the host reports it in its runtime observation.
type TerminalStateObservation struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Generation is the session's process generation (a restart starts a new one); 0 before the host has one.
	Generation uint64 `json:"generation"`
	// Participants are the live attachments, so participant lists need no edge probe.
	Participants []helperruntime.Participant `json:"participants,omitempty"`
}

// TerminalSessionOrder is what the server wants done to a session the host reported: "close" (someone closed it) or
// "delete" (its record was deleted). The host applies it and its next report settles the operation, so close and
// delete need no edge (Teleport's node does the same off the auth server's session tracker).
type TerminalSessionOrder struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

var ErrTerminalStatesInvalid = errors.New("terminal session states are invalid")

const (
	// maxTerminalStateObservations bounds one report; a host runs far fewer sessions.
	maxTerminalStateObservations = 1024
	// maxReportedParticipants bounds one session's reported attachments, maxReportedParticipantsTotal a whole report
	// (the request body is at most 1 MiB).
	maxReportedParticipants      = 32
	maxReportedParticipantsTotal = 1024
)

// hostTerminalStates are the host's session states (session/state.go); a session being deleted is still listed.
var hostTerminalStates = []string{"creating", "running", "exited", "restarting", "closing", "closed", "deleted"}

// RecordTerminalStates stores the signed host's report of its own sessions, so lists show them without an edge
// probe, and answers with what the host must still do. Only that machine's sessions change. A session someone closed
// (desired_state) is never reopened by a live report; one the server presumed gone that the host still runs shows
// running again. An unchanged state is rewritten at most every 5 minutes, which keeps it confirmed (lists trust a
// report for 15 minutes) without a write per heartbeat. The report is the host's whole list: a pending create of a
// listed session, a close of one listed as closed or no longer listed, and a delete of one no longer listed are
// settled; a closed session the host does not have (it never started, or is gone) is closed.
func (s *Service) RecordTerminalStates(ctx context.Context, environment, machine string, in []TerminalStateObservation) ([]TerminalSessionOrder, error) {
	if len(in) > maxTerminalStateObservations {
		return nil, ErrTerminalStatesInvalid
	}
	ids, states, generations, participants := make([]string, 0, len(in)), make([]string, 0, len(in)), make([]int64, 0, len(in)), make([]string, 0, len(in))
	total := 0
	for _, o := range in {
		if !terminalJoinID.MatchString(o.ID) || !slices.Contains(hostTerminalStates, o.State) || o.Generation > math.MaxInt64 || !validReportedParticipants(o.Participants) {
			return nil, ErrTerminalStatesInvalid
		}
		if total += len(o.Participants); total > maxReportedParticipantsTotal {
			return nil, ErrTerminalStatesInvalid
		}
		attached := o.Participants
		if attached == nil {
			attached = []helperruntime.Participant{}
		}
		encoded, err := json.Marshal(attached)
		if err != nil {
			return nil, err
		}
		ids, states, generations, participants = append(ids, o.ID), append(states, o.State), append(generations, int64(o.Generation)), append(participants, string(encoded))
	}
	closedReason := strings.ReplaceAll(terminalSnapshotClosedReasonSQL, "$2", "o.state")
	_, err := s.db.Pool().Exec(ctx, `WITH settled AS (UPDATE user_machine_terminal_session_operations op SET state='applied',completed_at=now(),updated_at=now(),last_error=NULL
 WHERE op.user_machine_id=$2 AND op.state='pending'
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (op.operation='create' AND op.terminal_session_id=ANY($3::text[])
  OR op.operation='close' AND (op.terminal_session_id<>ALL($3::text[]) OR EXISTS(SELECT 1 FROM unnest($3::text[],$4::text[]) AS o(id,state) WHERE o.id=op.terminal_session_id AND o.state IN ('closed','deleted')))
  OR op.operation='delete_history' AND op.terminal_session_id<>ALL($3::text[]))),
 absent AS (UPDATE user_machine_terminal_sessions s SET runtime_state='closed',closed_at=coalesce(s.closed_at,now()),closed_reason=coalesce(s.closed_reason,'user_closed'),updated_at=now(),version=version+1
 WHERE s.user_machine_id=$2 AND s.deleted_at IS NULL AND s.desired_state<>'open' AND s.runtime_state NOT IN ('closed','exited','deleted') AND s.id<>ALL($3::text[])
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL))
 UPDATE user_machine_terminal_sessions s SET runtime_state=o.state,
 closed_at=CASE WHEN o.state IN ('closed','exited','deleted') THEN coalesce(s.closed_at,now()) ELSE NULL END,
 closed_reason=`+closedReason+`,runtime_generation=nullif(o.generation,0),runtime_participants=o.participants::jsonb,last_runtime_sync_at=now(),updated_at=now()
 FROM unnest($3::text[],$4::text[],$5::bigint[],$6::text[]) AS o(id,state,generation,participants)
 WHERE s.id=o.id AND s.user_machine_id=$2 AND s.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (s.desired_state='open' OR o.state IN ('closed','exited','deleted'))
 AND o.generation >= coalesce(s.runtime_generation,0)
 AND (s.runtime_state IS DISTINCT FROM o.state OR s.runtime_generation IS DISTINCT FROM nullif(o.generation,0)
  OR s.runtime_participants IS DISTINCT FROM o.participants::jsonb
  OR s.last_runtime_sync_at IS NULL OR s.last_runtime_sync_at < now()-interval '5 minutes')`,
		environment, machine, ids, states, generations, participants)
	if err != nil {
		return nil, fmt.Errorf("record terminal session states: %w", err)
	}
	// After the new generation is stored, so a share granted meanwhile binds it rather than the one ended here.
	if err := s.endRestartedTerminalShares(ctx, environment, machine, ids, generations); err != nil {
		return nil, fmt.Errorf("end shares of restarted terminal sessions: %w", err)
	}
	orders, err := s.terminalSessionOrders(ctx, environment, machine, ids, states)
	if err != nil {
		return nil, fmt.Errorf("list terminal sessions the host must close or delete: %w", err)
	}
	return orders, nil
}

// terminalSessionOrders compares the report with what users asked for: a listed session someone closed that is not
// closed yet (an exited one keeps its scrollback until closed) is closed, a listed session whose record was deleted is
// deleted. Sessions the server has no record of are
// left alone.
func (s *Service) terminalSessionOrders(ctx context.Context, environment, machine string, ids, states []string) ([]TerminalSessionOrder, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT s.id,CASE WHEN s.deleted_at IS NULL THEN 'close' ELSE 'delete' END
 FROM unnest($3::text[],$4::text[]) AS o(id,state)
 JOIN user_machine_terminal_sessions s ON s.id=o.id AND s.user_machine_id=$2
 JOIN user_machines m ON m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL
 WHERE (s.deleted_at IS NOT NULL AND o.state<>'deleted')
  OR (s.deleted_at IS NULL AND s.desired_state<>'open' AND o.state NOT IN ('closed','deleted'))
 ORDER BY s.id`, environment, machine, ids, states)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TerminalSessionOrder, error) {
		var order TerminalSessionOrder
		return order, row.Scan(&order.ID, &order.Action)
	})
}

// validReportedParticipants bounds what the host reports of one session's attachments: identifiers the host got from
// signed attach credentials, so plain bounded text.
func validReportedParticipants(in []helperruntime.Participant) bool {
	if len(in) > maxReportedParticipants {
		return false
	}
	text := func(value string, limit int) bool {
		return value != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
	}
	for _, p := range in {
		if !text(p.AttachmentID, 128) || !text(p.AccountID, 128) || !text(p.ClientID, 128) || !text(p.Role, 32) || p.ConnectedAt.IsZero() {
			return false
		}
	}
	return true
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
