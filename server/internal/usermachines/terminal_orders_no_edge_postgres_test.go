package usermachines

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// noEdgeTerminal is a running native session on a machine with no edge, as its host reported it.
func noEdgeTerminal(t *testing.T) (workspaceMachineFixture, string, string) {
	t.Helper()
	f, _, _ := newWorkspaceDescriptorFixture(t)
	for _, query := range []string{
		`DELETE FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1`,
		`DELETE FROM paperboat.control_routes WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`,
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, query, f.machine); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	var environmentID string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT environment_id FROM paperboat.user_machines WHERE id=$1`, f.machine).Scan(&environmentID); err != nil {
		t.Fatal(err)
	}
	created, err := f.service.CreateConfiguredTerminalSession(workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"}), f.account, f.machine, "native", "native_"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	if orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: created.ID, State: "running", Generation: 1}}); err != nil || len(orders) != 0 {
		t.Fatalf("a running open session: orders %+v, %v; want none", orders, err)
	}
	return f, environmentID, created.ID
}

// pb session close with no edge: the host learns it from its own report's answer, closes the shell, and its next
// report settles the close, so the session ends closed and its record can be deleted, which the host then deletes too.
// (Only an edge could reach the host: the close stayed pending, the session "closing" and delete refused, forever.)
func TestNoEdgeCloseAndDeleteReachTheHostPostgres(t *testing.T) {
	f, environmentID, id := noEdgeTerminal(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	report := func(in ...TerminalStateObservation) []TerminalSessionOrder {
		t.Helper()
		orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, in)
		if err != nil {
			t.Fatal(err)
		}
		return orders
	}
	operation := func(kind string) (state string, attempts int) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT state,attempts FROM paperboat.user_machine_terminal_session_operations WHERE terminal_session_id=$1 AND operation=$2`, id, kind).Scan(&state, &attempts); err != nil {
			t.Fatal(err)
		}
		return state, attempts
	}
	if _, err := f.service.CloseTerminalSession(personal, f.account, f.machine, id); err != nil {
		t.Fatal(err)
	}
	// The worker cannot reach the host; waiting for the host's report is not a failed attempt.
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.user_machine_terminal_session_operations SET next_attempt_at=now() WHERE terminal_session_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := f.service.processDueTerminalSessionOperations(f.ctx); err != nil {
		t.Fatal(err)
	}
	if state, attempts := operation("close"); state != "pending" || attempts != 0 {
		t.Fatalf("close with no edge: %s after %d attempts; want pending, no attempt spent", state, attempts)
	}
	running := TerminalStateObservation{ID: id, State: "running", Generation: 1}
	if orders := report(running); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "close"}}) {
		t.Fatalf("the host still runs a closed session: orders %+v, want close %s", orders, id)
	}
	// A session the server has no record of is left alone.
	if orders := report(running, TerminalStateObservation{ID: "unknown_" + f.suffix, State: "running"}); len(orders) != 1 {
		t.Fatalf("a session the server has no record of was ordered: %+v", orders)
	}
	closed := TerminalStateObservation{ID: id, State: "closed", Generation: 1}
	if orders := report(closed); len(orders) != 0 {
		t.Fatalf("a closed session was ordered again: %+v", orders)
	}
	if state, _ := operation("close"); state != "applied" {
		t.Fatalf("close after the host reported it closed = %s, want applied", state)
	}
	sessions, err := f.service.ListTerminalSessions(personal, f.account, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	if at := slices.IndexFunc(sessions, func(s TerminalSession) bool { return s.ID == id }); at < 0 || sessions[at].State != "closed" {
		t.Fatalf("the closed session lists as %+v", sessions)
	}
	// A late running report cannot reopen it.
	if orders := report(running); len(orders) != 1 || orders[0].Action != "close" {
		t.Fatalf("a late running report: orders %+v, want close again", orders)
	}
	var runtime string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT runtime_state FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, id).Scan(&runtime); err != nil || runtime != "closed" {
		t.Fatalf("a late running report reopened the session: %s, %v", runtime, err)
	}
	report(closed)
	if _, err := f.service.DeleteTerminalSession(personal, f.account, f.machine, id); err != nil {
		t.Fatalf("delete after the host closed it: %v", err)
	}
	if orders := report(closed); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "delete"}}) {
		t.Fatalf("the host still lists a deleted session: orders %+v, want delete %s", orders, id)
	}
	// The host's whole list no longer has it (here: an empty list), so the delete is settled.
	report()
	if state, _ := operation("delete_history"); state != "applied" {
		t.Fatalf("delete after the host dropped the session = %s, want applied", state)
	}
}
