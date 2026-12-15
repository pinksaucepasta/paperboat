package usermachines

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A native terminal (pb, the app) is ready with no edge at all, and the create its attach starts itself (create-or-get)
// is the client's from then on: the worker, which reaches a host only through the edge, never retries or fails it.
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
	// The app's create (POST /v1/machines/{id}/terminal-sessions): the server cannot start the shell without an edge,
	// so its first attempt is recorded as failed and the next one would end the creation.
	created, err := f.service.CreateConfiguredTerminalSession(personal, f.account, f.machine, "native", "native_"+f.suffix)
	if err != nil {
		t.Fatal(err)
	}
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

	exec(`UPDATE paperboat.user_machine_terminal_session_operations SET next_attempt_at=now() WHERE terminal_session_id=$1`, created.ID)
	if err := f.service.processDueTerminalSessionOperations(f.ctx); err != nil {
		t.Fatal(err)
	}
	var operation, runtime string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT o.state,s.runtime_state FROM paperboat.user_machine_terminal_session_operations o JOIN paperboat.user_machine_terminal_sessions s ON s.id=o.terminal_session_id WHERE s.id=$1 AND o.operation='create'`, created.ID).Scan(&operation, &runtime); err != nil {
		t.Fatal(err)
	}
	if operation != "applied" || runtime == "failed" {
		t.Fatalf("native-created session: create %s, runtime %s; want the create handed to the client and the session not failed", operation, runtime)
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
	// Another machine cannot report this session.
	if err := f.service.RecordTerminalStates(f.ctx, "env_other", "um_other", running); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "unavailable" {
		t.Fatalf("another machine's report changed the session to %q", state)
	}
	if err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, running); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "running" {
		t.Fatalf("a host-reported running session with no edge lists as %q, want running", state)
	}
	if err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: created.ID, State: "bogus"}}); !errors.Is(err, ErrTerminalStatesInvalid) {
		t.Fatalf("an unknown state = %v, want ErrTerminalStatesInvalid", err)
	}
	if err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: created.ID, State: "exited"}}); err != nil {
		t.Fatal(err)
	}
	if state := listed(); state != "closed" {
		t.Fatalf("a host-reported exited session lists as %q, want closed", state)
	}
}
