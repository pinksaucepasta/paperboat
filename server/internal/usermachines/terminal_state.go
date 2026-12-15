package usermachines

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// TerminalStateObservation is one session's lifecycle state, as the host reports it in its runtime observation.
type TerminalStateObservation struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

var ErrTerminalStatesInvalid = errors.New("terminal session states are invalid")

// maxTerminalStateObservations bounds one report; a host runs far fewer sessions.
const maxTerminalStateObservations = 1024

var hostTerminalStates = []string{"creating", "running", "exited", "restarting", "closing", "closed"}

// RecordTerminalStates stores the signed host's report of its own sessions, so lists show them without an edge
// probe. Only that machine's sessions change; an unchanged state is rewritten at most every 5 minutes, which keeps
// it confirmed (lists trust a report for 15 minutes) without a write per heartbeat.
func (s *Service) RecordTerminalStates(ctx context.Context, environment, machine string, in []TerminalStateObservation) error {
	if len(in) > maxTerminalStateObservations {
		return ErrTerminalStatesInvalid
	}
	ids, states := make([]string, 0, len(in)), make([]string, 0, len(in))
	for _, o := range in {
		if !terminalJoinID.MatchString(o.ID) || !slices.Contains(hostTerminalStates, o.State) {
			return ErrTerminalStatesInvalid
		}
		ids, states = append(ids, o.ID), append(states, o.State)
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
 closed_at=CASE WHEN o.state IN ('closed','exited') THEN coalesce(s.closed_at,now()) ELSE NULL END,
 closed_reason=`+closedReason+`,last_runtime_sync_at=now(),updated_at=now()
 FROM unnest($3::text[],$4::text[]) AS o(id,state)
 WHERE s.id=o.id AND s.user_machine_id=$2 AND s.deleted_at IS NULL
 AND EXISTS(SELECT 1 FROM user_machines m WHERE m.id=$2 AND m.environment_id=$1 AND m.deleted_at IS NULL)
 AND (s.runtime_state IS DISTINCT FROM o.state OR s.last_runtime_sync_at IS NULL OR s.last_runtime_sync_at < now()-interval '5 minutes')`,
		environment, machine, ids, states)
	return err
}
