package usermachines

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/helperruntime"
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
	if orders := report(closed); !slices.Equal(orders, []TerminalSessionOrder{{ID: id, Action: "delete"}}) {
		t.Fatalf("the host still lists a deleted session: orders %+v, want delete %s", orders, id)
	}
	// The host's whole list no longer has it (here: an empty list), so the delete is settled.
	report()
	if state, _ := operation("delete_history"); state != "applied" {
		t.Fatalf("delete after the host dropped the session = %s, want applied", state)
	}
}

// pb session participants with no edge: who is attached comes from the host's signed report, not only from a live
// snapshot through an edge ("Live participants unavailable" while a viewer was attached).
func TestNoEdgeParticipantsComeFromTheHostReportPostgres(t *testing.T) {
	f, environmentID, id := noEdgeTerminal(t)
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	viewer := helperruntime.Participant{AttachmentID: "attachment_" + f.suffix, AccountID: f.account, ClientID: "cli_" + f.suffix, Role: "interactive", ConnectedAt: time.Now().UTC()}
	shared := func(in ...helperruntime.Participant) SharedTerminalSession {
		t.Helper()
		if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: id, State: "running", Generation: 1, Participants: in}}); err != nil {
			t.Fatal(err)
		}
		item, err := f.service.TerminalSessionSharing(personal, f.account, id)
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	if item := shared(viewer); !item.ParticipantsAvailable || len(item.Participants) != 1 || item.Participants[0].AttachmentID != viewer.AttachmentID || item.State != "running" {
		t.Fatalf("an attached session with no edge: available=%v participants=%+v state=%s", item.ParticipantsAvailable, item.Participants, item.State)
	}
	if item := shared(); !item.ParticipantsAvailable || len(item.Participants) != 0 || item.State != "running" {
		t.Fatalf("after the viewer left: available=%v participants=%+v state=%s", item.ParticipantsAvailable, item.Participants, item.State)
	}
	// A report is bounded.
	many := make([]helperruntime.Participant, maxReportedParticipants+1)
	for i := range many {
		many[i] = viewer
	}
	if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: id, State: "running", Generation: 1, Participants: many}}); !errors.Is(err, ErrTerminalStatesInvalid) {
		t.Fatalf("%d participants = %v, want ErrTerminalStatesInvalid", len(many), err)
	}
	// The same check as a live snapshot's: a known role, each attachment once.
	unknownRole, twice := viewer, []helperruntime.Participant{viewer, viewer}
	unknownRole.Role = "admin"
	for _, bad := range [][]helperruntime.Participant{{unknownRole}, twice} {
		if _, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: id, State: "running", Generation: 1, Participants: bad}}); !errors.Is(err, ErrTerminalStatesInvalid) {
			t.Fatalf("participants %+v = %v, want ErrTerminalStatesInvalid", bad, err)
		}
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
	orders, err := f.service.RecordTerminalStates(f.ctx, environmentID, f.machine, []TerminalStateObservation{{ID: started, State: "running", Generation: 1}})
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
