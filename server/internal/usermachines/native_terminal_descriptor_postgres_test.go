package usermachines

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A native terminal (pb, the app) is ready with no edge at all. Its attach starts the shell itself (create-or-get); the
// worker, which reaches a host only through the edge, waits for one without failing the create, and the host's own
// report settles it.
// (Browser terminals keep needing a managed edge: runtimeattachment's region_carriers and holders tests.)
func TestNativeTerminalDescriptorNeedsNoEdgePostgres(t *testing.T) {
	f, source, _ := newWorkspaceDescriptorFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	// Take the machine's edge away: no carrier, no runtime route.
	exec(`DELETE FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1`, f.machine)
	exec(`DELETE FROM paperboat.control_routes WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, f.machine)
	var environmentID string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT environment_id FROM paperboat.user_machines WHERE id=$1`, f.machine).Scan(&environmentID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Queries().GetActiveHelperRouteForEnvironment(f.ctx, environmentID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("machine still has an edge route: %v", err)
	}
	f.service.policy.TerminalCreateMaxAttempts = 2
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	// The app's create (POST /v1/machines/{id}/terminal-sessions): the server cannot start the shell without an edge.
	// Two attempts would end a creation the host refused, but waiting for an edge is not an attempt.
	created, err := f.service.CreateConfiguredTerminalSession(personal, f.account, f.machine, "native", "native_"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	// Creating the same idempotency key again adds no second terminal.started row.
	if again, err := f.service.CreateConfiguredTerminalSession(personal, f.account, f.machine, "native", "native_"+f.suffix); err != nil || again.ID != created.ID {
		t.Fatalf("duplicate create: %+v %v", again, err)
	}
	checkEvent := func(event, actorType, reason string) {
		t.Helper()
		rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(metadata->>'reason','')
 FROM paperboat.audit_events WHERE event_type=$1 AND resource_id=$2`, event, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var gotActorType, gotActorID, gotResult, gotResourceType, gotReason string
			if err := rows.Scan(&gotActorType, &gotActorID, &gotResult, &gotResourceType, &gotReason); err != nil {
				t.Fatal(err)
			}
			if gotActorType != actorType || gotActorID != f.account || gotResult != "success" || gotResourceType != "terminal_session" || gotReason != reason {
				t.Fatalf("%s row = actor_type=%q actor_user_id=%q result=%q resource_type=%q reason=%q", event, gotActorType, gotActorID, gotResult, gotResourceType, gotReason)
			}
			count++
		}
		if rows.Err() != nil || count != 1 {
			t.Fatalf("%s count = %d, want 1 (%v)", event, count, rows.Err())
		}
	}
	checkEvent("terminal.started", "user", "")
	// The app polls readiness until it is connectable (461 polls in 10 minutes when this waited for an edge).
	if ready, err := f.service.ConnectionReadinessForTerminalSession(personal, f.account, f.machine, created.ID); err != nil || !ready.Connectable {
		t.Fatalf("readiness without an edge: connectable=%v status=%s err=%v", ready.Connectable, ready.Status, err)
	}
	descriptor, err := f.service.ConnectTerminalSession(personal, f.account, source, f.machine, "cli_"+f.suffix, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !descriptor.Connectable || descriptor.Status != "ready" || descriptor.Terminal == nil || descriptor.Terminal.SessionID != created.ID || descriptor.Terminal.Auth.Token == "" {
		t.Fatalf("native descriptor without an edge: connectable=%v status=%s reason=%s", descriptor.Connectable, descriptor.Status, descriptor.Reason)
	}
	if descriptor.FileTransfer == nil || descriptor.FileTransfer.Endpoint != "https://"+f.machine+"/v1/file-transfers" || descriptor.FileTransfer.DestinationMachineID != f.machine {
		t.Fatalf("in-terminal upload endpoint = %+v, want the machine-named native endpoint", descriptor.FileTransfer)
	}

	// pb send inside that terminal (a terminal-session upload) streams natively too: no route needed.
	upload, err := f.service.FileTransferDescriptorForRequest(personal, f.account, f.machine, f.machine, "self-cli", created.ID, "", "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
	if err != nil || upload.Endpoint != "https://"+f.machine+"/v1/file-transfers" {
		t.Fatalf("terminal-session upload without an edge = %q, %v", upload.Endpoint, err)
	}

	createState := func() (operation, runtime string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT o.state,s.runtime_state FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id WHERE s.id=$1 AND o.operation='create'`, created.ID).Scan(&operation, &runtime); err != nil {
			t.Fatal(err)
		}
		return operation, runtime
	}
	// The descriptor leaves the create alone: a client that never attaches leaves it for the worker (the browser
	// cannot create a session on the host).
	if operation, _ := createState(); operation != "pending" {
		t.Fatalf("the descriptor settled the create (%s) before the host had the session", operation)
	}
	// With no edge the worker cannot start the shell; waiting for one spends no attempt and fails nothing.
	for i := 0; i < 3; i++ {
		exec(`UPDATE paperboat.user_machine_terminal_session_operations SET next_attempt_at=now() WHERE terminal_session_id=$1`, created.ID)
		if err := f.service.processDueTerminalSessionOperations(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if operation, runtime := createState(); operation != "pending" || runtime == "failed" {
		t.Fatalf("worker with no edge: create %s, runtime %s; want it waiting and the session not failed", operation, runtime)
	}

	// Lists learn the session's state from the host's signed runtime observation, not from an edge probe.
	listed := func() string {
		t.Helper()
		sessions, err := f.service.ListTerminalSessions(personal, f.account, f.machine)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range sessions {
			if s.ID == created.ID {
				return s.State
			}
		}
		t.Fatalf("session %s not listed", created.ID)
		return ""
	}
	if state := listed(); state != "unavailable" {
		t.Fatalf("before the host reports it, the session lists as %q", state)
	}
	running := []TerminalStateObservation{{ID: created.ID, State: "running"}}
	// Another machine cannot report this session, nor can this machine id under another environment.
	if _, err := f.service.RecordTerminalStates(f.ctx, "env_other", "um_other", false, running); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.RecordTerminalStates(f.ctx, "env_other", f.machine, false, running); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "unavailable" {
		t.Fatalf("a report from the wrong machine or environment changed the session to %q", state)
	}
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, running); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "running" {
		t.Fatalf("a host-reported running session with no edge lists as %q, want running", state)
	}
	// The host has the session, so its create is settled; a worker attempt that gives up afterwards (it raced the
	// report) leaves the running session alone.
	if operation, _ := createState(); operation != "applied" {
		t.Fatalf("create after the host's report = %s, want applied", operation)
	}
	var operationID string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT id FROM paperboat.user_machine_terminal_session_operations WHERE terminal_session_id=$1 AND operation='create'`, created.ID).Scan(&operationID); err != nil {
		t.Fatal(err)
	}
	_ = f.service.failTerminalSessionCreation(f.ctx, operationID, created.ID, errors.New("late worker attempt"))
	if operation, runtime := createState(); operation != "applied" || runtime != "running" {
		t.Fatalf("a late give-up after the host's report: create %s, runtime %s", operation, runtime)
	}
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, []TerminalStateObservation{{ID: created.ID, State: "bogus"}}); !errors.Is(err, ErrTerminalStatesInvalid) {
		t.Fatalf("an unknown state = %v, want ErrTerminalStatesInvalid", err)
	}
	// A session being deleted is part of the host's list; the rest of the report still counts.
	other := "native_other_" + f.suffix
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name) VALUES($1,$2,$3,'other')`, other, f.machine, f.account)
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, []TerminalStateObservation{{ID: other, State: "deleted"}, {ID: created.ID, State: "exited"}}); err != nil {
		t.Fatalf("a report listing a deleted session = %v", err)
	}
	if state := listed(); state != "closed" {
		t.Fatalf("a host-reported exited session lists as %q, want closed", state)
	}
	checkEvent("terminal.ended", "system", "exited")
	// A session someone closed stays closed whatever the host reports; one the server only presumed gone (desired
	// still open) shows running again, as the host still runs it.
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET desired_state='closed' WHERE id=$1`, created.ID)
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, running); err != nil {
		t.Fatal(err)
	}
	var reopened string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT runtime_state FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, created.ID).Scan(&reopened); err != nil || reopened != "exited" {
		t.Fatalf("a closed session after a live report: runtime %s, %v", reopened, err)
	}
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET desired_state='open',runtime_state='closed',closed_reason='host_gone' WHERE id=$1`, created.ID)
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, false, running); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "running" {
		t.Fatalf("a session the host still runs lists as %q after the server presumed it gone", state)
	}
}

// A browser-created session on a machine with no edge, that no native client starts, does not wait for an edge
// forever: after terminalCreateEdgeWait its create ends and the session shows failed.
func TestNoEdgeCreateEndsAfterItsWaitPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	exec(`DELETE FROM paperboat.runtime_carrier_attachments WHERE machine_id=$1`, f.machine)
	exec(`DELETE FROM paperboat.control_routes WHERE environment_id=(SELECT environment_id FROM paperboat.user_machines WHERE id=$1)`, f.machine)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	created, err := f.service.CreateConfiguredTerminalSession(personal, f.account, f.machine, "waiting", "waiting_"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
	due := func() {
		t.Helper()
		exec(`UPDATE paperboat.user_machine_terminal_session_operations SET next_attempt_at=now() WHERE terminal_session_id=$1`, created.ID)
		if err := f.service.processDueTerminalSessionOperations(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (operation, lastError, runtime string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT o.state,coalesce(o.last_error,''),s.runtime_state FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id WHERE s.id=$1 AND o.operation='create'`, created.ID).Scan(&operation, &lastError, &runtime); err != nil {
			t.Fatal(err)
		}
		return
	}
	due()
	if operation, lastError, runtime := state(); operation != "pending" || lastError != "no_edge_route" || runtime == "failed" {
		t.Fatalf("waiting create: %s %s %s", operation, lastError, runtime)
	}
	exec(`UPDATE paperboat.user_machine_terminal_session_operations SET created_at=now()-interval '11 minutes' WHERE terminal_session_id=$1`, created.ID)
	due()
	if operation, lastError, runtime := state(); operation != "failed" || lastError != "no_edge_route_timeout" || runtime != "failed" {
		t.Fatalf("create past its edge wait: %s %s %s; want failed, no_edge_route_timeout, failed", operation, lastError, runtime)
	}
}
