package usermachines

import (
	"fmt"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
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
	if orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, []TerminalStateObservation{{ID: created.ID, State: "running", Generation: 1}}); err != nil || len(orders) != 0 {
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
		orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, in)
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
	checkEvent := func(event string) {
		t.Helper()
		rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type
 FROM paperboat.audit_events WHERE event_type=$1 AND resource_id=$2`, event, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var actorType, actorID, result, resourceType string
			if err := rows.Scan(&actorType, &actorID, &result, &resourceType); err != nil {
				t.Fatal(err)
			}
			if actorType != "user" || actorID != f.account || result != "success" || resourceType != "terminal_session" {
				t.Fatalf("%s row = actor_type=%q actor_user_id=%q result=%q resource_type=%q", event, actorType, actorID, result, resourceType)
			}
			count++
		}
		if rows.Err() != nil || count != 1 {
			t.Fatalf("%s count = %d, want 1 (%v)", event, count, rows.Err())
		}
	}
	if _, err := f.service.CloseTerminalSession(personal, f.account, f.machine, id); err != nil {
		t.Fatal(err)
	}
	checkEvent("terminal.ended")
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
	// An exited session still holds its scrollback on the host: it is closed too, and only closed settles the close.
	if orders := report(TerminalStateObservation{ID: id, State: "exited", Generation: 1}); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "close"}}) {
		t.Fatalf("an exited closed session: orders %+v, want close %s", orders, id)
	}
	if state, _ := operation("close"); state != "pending" {
		t.Fatalf("close after the host reported the session exited = %s, want pending until closed", state)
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
	checkEvent("terminal.ended")
	checkEvent("terminal.deleted")
	if orders := report(closed); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "delete"}}) {
		t.Fatalf("the host still lists a deleted session: orders %+v, want delete %s", orders, id)
	}
	// Missing from the report is not gone: the history may still be on the host. Only the host's word settles the delete.
	if orders := report(); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "delete"}}) {
		t.Fatalf("the host does not list a deleted session: orders %+v, want delete %s", orders, id)
	}
	if state, _ := operation("delete_history"); state != "pending" {
		t.Fatalf("delete of a session missing from the report = %s, want pending", state)
	}
	if orders := report(TerminalStateObservation{ID: id, State: "deleted"}); len(orders) != 0 {
		t.Fatalf("a session the host deleted was ordered again: %+v", orders)
	}
	if state, _ := operation("delete_history"); state != "applied" {
		t.Fatalf("delete after the host named the session as deleted = %s, want applied", state)
	}
}

// A session closed before any native client started it never existed on the host: the host's whole list, which lacks
// it, settles the close and the session ends closed, so its record can be deleted. (It waited for the operation's age
// bound and never became deletable; the edge path read "unknown session" as closed.)
func TestNoEdgeCloseOfASessionTheHostNeverHadSettlesPostgres(t *testing.T) {
	f, environmentID, started := noEdgeTerminal(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	never, err := f.service.CreateConfiguredTerminalSession(personal, f.account, f.machine, "never", "never_"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CloseTerminalSession(personal, f.account, f.machine, never.ID); err != nil {
		t.Fatal(err)
	}
	// A report the host could not make whole says nothing about it: its shell may run in a process that did not answer.
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, true, []TerminalStateObservation{{ID: started, State: "running", Generation: 1}}); err != nil {
		t.Fatal(err)
	}
	var waits bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT o.state='pending' AND s.runtime_state<>'closed' FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id WHERE s.id=$1 AND o.operation='close'`, never.ID).Scan(&waits); err != nil || !waits {
		t.Fatalf("a partial report settled the close of a terminal it lacks (%v)", err)
	}
	orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, []TerminalStateObservation{{ID: started, State: "running", Generation: 1}})
	if err != nil || len(orders) != 0 {
		t.Fatalf("report without the never-started session: orders %+v, %v; want none", orders, err)
	}
	var operation, runtime string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT o.state,s.runtime_state FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id WHERE s.id=$1 AND o.operation='close'`, never.ID).Scan(&operation, &runtime); err != nil {
		t.Fatal(err)
	}
	if operation != "applied" || runtime != "closed" {
		t.Fatalf("close of a session the host never had: operation %s, runtime %s; want applied, closed", operation, runtime)
	}
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT runtime_state FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, started).Scan(&runtime); err != nil || runtime != "running" {
		t.Fatalf("the listed open session became %s, %v", runtime, err)
	}
	if _, err := f.service.DeleteTerminalSession(personal, f.account, f.machine, never.ID); err != nil {
		t.Fatalf("delete of the closed never-started session: %v", err)
	}
}

// A deleted session missing from a report, full or not, may still be on the host: its delete stays pending and is ordered
// until the host names it as deleted. (Missing counted as gone: the history stayed on the host
// and showed as deleted.) More pending deletes than one answer orders all get their turn, the oldest first.
func TestAReportSettlesOnlyDeletesTheHostNamesPostgres(t *testing.T) {
	f, environmentID, _ := noEdgeTerminal(t)
	const pending = terminalprotocol.MaxDeletedTerminals + 20
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,idempotency_key,desired_state,runtime_state,closed_reason,closed_at,deleted_at)
 SELECT 'gone'||g||'_'||$1::text,$2,$3,'gone-'||g,'gone'||g||'_'||$1::text,'deleted','closed','user_closed',now(),now() FROM generate_series(1,$4::int) g`, f.suffix, f.machine, f.account, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.user_machine_terminal_session_operations(id,user_machine_id,terminal_session_id,operation,created_at)
 SELECT 'op_gone'||g||'_'||$1::text,$2,'gone'||g||'_'||$1::text,'delete_history',now()-make_interval(mins=>1000-g) FROM generate_series(1,$3::int) g`, f.suffix, f.machine, pending); err != nil {
		t.Fatal(err)
	}
	unsettled := func() (count int) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.user_machine_terminal_session_operations WHERE user_machine_id=$1 AND operation='delete_history' AND state='pending'`, f.machine).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	full := make([]TerminalStateObservation, terminalprotocol.MaxListedTerminals)
	for i := range full {
		full[i] = TerminalStateObservation{ID: fmt.Sprintf("kept%d_%s", i, f.suffix), State: "closed", Generation: 1}
	}
	report := func(in []TerminalStateObservation) []TerminalSessionOrder {
		t.Helper()
		orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, in)
		if err != nil {
			t.Fatal(err)
		}
		return orders
	}
	orders := report(full)
	if len(orders) != terminalprotocol.MaxDeletedTerminals || unsettled() != pending {
		t.Fatalf("a full report: %d orders, %d deletes pending; want %d and %d", len(orders), unsettled(), terminalprotocol.MaxDeletedTerminals, pending)
	}
	for g := 1; g <= terminalprotocol.MaxDeletedTerminals; g++ {
		if want := (TerminalSessionOrder{ID: fmt.Sprintf("gone%d_%s", g, f.suffix), Action: "delete"}); !slices.Contains(orders, want) {
			t.Fatalf("the oldest deletes are not all ordered: %+v is missing", want)
		}
	}
	// The host names what it deleted beside its full list: exactly those settle, and the others get their turn.
	named := slices.Clone(full)
	for _, order := range orders {
		named = append(named, TerminalStateObservation{ID: order.ID, State: "deleted"})
	}
	if orders = report(named); len(orders) != 20 || unsettled() != 20 {
		t.Fatalf("after the host named %d as deleted: %d orders, %d pending; want 20 and 20", terminalprotocol.MaxDeletedTerminals, len(orders), unsettled())
	}
	// A short report proves no more than a full one.
	if last := report(nil); len(last) != 20 || unsettled() != 20 {
		t.Fatalf("an empty report: %d orders, %d pending; want 20 and 20", len(last), unsettled())
	}
	named = nil
	for _, order := range orders {
		named = append(named, TerminalStateObservation{ID: order.ID, State: "deleted"})
	}
	if orders = report(named); len(orders) != 0 || unsettled() != 0 {
		t.Fatalf("after the host named the rest: %d orders, %d pending; want none", len(orders), unsettled())
	}
}
