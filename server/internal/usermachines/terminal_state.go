package usermachines

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// TerminalStateObservation is one session's lifecycle state, as the host reports it in its runtime observation.
type TerminalStateObservation struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Generation is the session's process generation (a restart starts a new one); 0 before the host has one.
	Generation uint64 `json:"generation"`
	// InUse is whether anybody is attached; the host never says who to the server.
	InUse bool `json:"in_use"`
	// Attention is "needs_you" or "done" while the terminal's owner is to be told so, else empty.
	Attention string `json:"attention,omitempty"`
}

// TerminalSessionOrder is what the server wants done to a session: "close" (someone closed one the host reported) or
// "delete" (its record was deleted; the host may not have listed it). The host applies it and its next report settles
// the operation, so close and delete need no edge (Teleport's node does the same off the auth server's session tracker).
type TerminalSessionOrder struct {
	ID     string `json:"id"`
	Action string `json:"action"`
}

var ErrTerminalStatesInvalid = errors.New("terminal session states are invalid")

// maxTerminalStateObservations bounds one report.
const maxTerminalStateObservations = terminalprotocol.MaxListedTerminals + terminalprotocol.MaxDeletedTerminals

// hostTerminalStates are the host's session states (session/state.go); a session being deleted is still listed.
var hostTerminalStates = []string{"creating", "running", "exited", "restarting", "closing", "closed", "deleted"}

// terminalAttentions are what a machine may say of a terminal's program: nothing, that it needs the owner, that long work is over.
var terminalAttentions = []string{"", "needs_you", "done"}

// attentionGap is the least time between two wake-ups for one terminal. The machine keeps a longer one (30 s,
// session/program_status.go noticeGap); this one holds a machine that does not.
const attentionGap = "20 seconds"

// RecordTerminalStates stores the signed host's report of its own sessions, so lists show them without an edge
// probe, and answers with what the host must still do. Only that machine's sessions change. A session someone closed
// (desired_state) is never reopened by a live report; one the server presumed gone that the host still runs shows
// running again. An unchanged state is rewritten at most every 5 minutes, which keeps it confirmed (lists trust a
// report for terminalReportFresh). The report is the host's whole list of running sessions, but it can lack
// ended ones whose history is still on the host. So a pending create of a listed session, a close of one listed as
// closed or no longer listed, and a delete of one reported as deleted are settled, never a delete of a missing one; a
// closed session the host does not have (it never started, or is gone) is closed; an open one the host had and no longer
// lists is not confirmed any more, so lists show it unavailable and the next sweep asks the host. From a partial report,
// one the host could not make whole, nothing is settled or closed because it is missing.
func (s *Service) RecordTerminalStates(ctx context.Context, environment, machine string, partial bool, in []TerminalStateObservation) ([]TerminalSessionOrder, error) {
	if len(in) > maxTerminalStateObservations {
		return nil, ErrTerminalStatesInvalid
	}
	ids, states, generations := make([]string, 0, len(in)), make([]string, 0, len(in)), make([]int64, 0, len(in))
	inUse, attention := make([]bool, 0, len(in)), make([]string, 0, len(in))
	for _, o := range in {
		if !terminalJoinID.MatchString(o.ID) || !slices.Contains(hostTerminalStates, o.State) || o.Generation > math.MaxInt64 || !slices.Contains(terminalAttentions, o.Attention) {
			return nil, ErrTerminalStatesInvalid
		}
		ids, states, generations = append(ids, o.ID), append(states, o.State), append(generations, int64(o.Generation))
		if o.State != "running" {
			o.Attention = "" // over: nobody is called to it
		}
		inUse, attention = append(inUse, o.InUse), append(attention, o.Attention)
	}
	// News too soon after the last is held back: it is stored, and wakes, with the first report after the gap.
	news := `o.attention NOT IN ('',s.attention)`
	free := `coalesce(s.attention_at<now()-interval '` + attentionGap + `',true)`
	closedReason := strings.ReplaceAll(terminalSnapshotClosedReasonSQL, "$2", "o.state")
	rows, err := s.db.Pool().Query(ctx, `WITH settled AS (UPDATE user_machine_terminal_session_operations op SET state='applied',completed_at=now(),updated_at=now(),last_error=NULL
 WHERE op.user_machine_id=$2 AND op.state='pending'
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (op.operation='create' AND op.terminal_session_id=ANY($3::text[])
  OR op.operation='close' AND (NOT $8 AND op.terminal_session_id<>ALL($3::text[]) OR EXISTS(SELECT 1 FROM unnest($3::text[],$4::text[]) AS o(id,state) WHERE o.id=op.terminal_session_id AND o.state IN ('closed','deleted')))
  OR op.operation='delete_history' AND EXISTS(SELECT 1 FROM unnest($3::text[],$4::text[]) AS o(id,state) WHERE o.id=op.terminal_session_id AND o.state='deleted'))),
 absent AS (UPDATE user_machine_terminal_sessions s SET runtime_state='closed',closed_at=coalesce(s.closed_at,now()),closed_reason=coalesce(s.closed_reason,'user_closed'),updated_at=now(),version=version+1
 WHERE s.user_machine_id=$2 AND s.deleted_at IS NULL AND s.desired_state<>'open' AND s.runtime_state NOT IN ('closed','exited','deleted') AND NOT $8 AND s.id<>ALL($3::text[])
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)),
 unlisted AS (UPDATE user_machine_terminal_sessions s SET last_runtime_sync_at=now()-`+terminalReportFreshSQL+`
 WHERE s.user_machine_id=$2 AND s.deleted_at IS NULL AND s.desired_state='open' AND s.runtime_state NOT IN ('closed','exited','deleted') AND s.id<>ALL($3::text[])
 AND s.last_runtime_sync_at>now()-`+terminalReportFreshSQL+`
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)),
 reported AS (UPDATE user_machine_terminal_sessions s SET runtime_state=o.state,
 closed_at=CASE WHEN o.state IN ('closed','exited','deleted') THEN coalesce(s.closed_at,now()) ELSE NULL END,
 closed_reason=`+closedReason+`,runtime_generation=nullif(o.generation,0),last_runtime_sync_at=now(),updated_at=now(),in_use=o.in_use,
 attention=CASE WHEN `+news+` AND NOT `+free+` THEN '' ELSE o.attention END,attention_at=CASE WHEN `+news+` AND `+free+` THEN now() ELSE s.attention_at END
 FROM unnest($3::text[],$4::text[],$5::bigint[],$6::boolean[],$7::text[]) AS o(id,state,generation,in_use,attention)
 WHERE s.id=o.id AND s.user_machine_id=$2 AND s.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (s.desired_state='open' OR o.state IN ('closed','exited','deleted'))
 AND o.generation >= coalesce(s.runtime_generation,0)
 AND (s.runtime_state IS DISTINCT FROM o.state OR s.runtime_generation IS DISTINCT FROM nullif(o.generation,0) OR s.in_use<>o.in_use OR s.attention<>o.attention
  OR s.last_runtime_sync_at IS NULL OR s.last_runtime_sync_at < now()-interval '5 minutes')
 RETURNING s.owner_account,s.attention<>'' AND s.attention_at=now() AS news)`+phonesToWake,
		environment, machine, ids, states, generations, inUse, attention, partial)
	if err != nil {
		return nil, fmt.Errorf("record terminal session states: %w", err)
	}
	phones, err := pgx.CollectRows(rows, pgx.RowToStructByPos[phoneToWake])
	if err != nil {
		return nil, fmt.Errorf("record terminal session states: %w", err)
	}
	if s.wakePhone != nil {
		for _, phone := range phones {
			go s.wake(context.WithoutCancel(ctx), phone.ID, phone.Address)
		}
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
// deleted, and so are the oldest pending deletes of unlisted ones, as many as the next report has
// room to name. Sessions the server has no record of are left alone.
func (s *Service) terminalSessionOrders(ctx context.Context, environment, machine string, ids, states []string) ([]TerminalSessionOrder, error) {
	rows, err := s.db.Pool().Query(ctx, `SELECT s.id,CASE WHEN s.deleted_at IS NULL THEN 'close' ELSE 'delete' END
 FROM unnest($3::text[],$4::text[]) AS o(id,state)
 JOIN user_machine_terminal_sessions s ON s.id=o.id AND s.user_machine_id=$2
 JOIN user_machines m ON m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL
 WHERE (s.deleted_at IS NOT NULL AND o.state<>'deleted')
  OR (s.deleted_at IS NULL AND s.desired_state<>'open' AND o.state NOT IN ('closed','deleted'))
 UNION ALL (SELECT op.terminal_session_id,'delete' FROM user_machine_terminal_session_operations op
 JOIN user_machines m ON m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL
 WHERE op.user_machine_id=$2 AND op.state='pending' AND op.operation='delete_history' AND op.terminal_session_id<>ALL($3::text[])
 ORDER BY op.created_at,op.id LIMIT $5)`, environment, machine, ids, states, terminalprotocol.MaxDeletedTerminals)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TerminalSessionOrder, error) {
		var order TerminalSessionOrder
		return order, row.Scan(&order.ID, &order.Action)
	})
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
