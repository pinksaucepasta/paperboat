package usermachines

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Without a chosen workspace pb exec and pb ssh to a team's machine act in that team, whoever enrolled it, and a terminal
// there takes that machine as its own destination.
func TestActingOnATeamsMachineWithoutAWorkspacePostgres(t *testing.T) {
	f, _, signer := newWorkspaceDescriptorFixture(t)
	mate, stranger, app := addTeammate(t, f), "tm_stranger_"+f.suffix, "tm_op_app_"+f.suffix
	addCLISession(t, f, app, mate, "app")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(context.WithoutCancel(f.ctx), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, stranger)
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, mate)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2,configured_capabilities=array_append(configured_capabilities,'ssh_host'),observed_capabilities=array_append(observed_capabilities,'ssh_host') WHERE id=$1`, f.machine, f.teamOne)
	t.Cleanup(func() {
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
		exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, f.account)
		exec(`DELETE FROM paperboat.users WHERE id=$1`, stranger)
	})
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "exec", "managed_ssh", "files")
	operation := 0
	operate := func(account, session string) error {
		t.Helper()
		operation++
		id := "operation_team_" + f.suffix + "_" + string(rune('a'+operation))
		descriptor, err := f.service.ExecDescriptor(f.ctx, account, phoneID(session), f.machine, session, id)
		if err != nil {
			return err
		}
		claims, err := signer.VerifyCredential(descriptor.Auth.Token, "https://api.paperboat.test", "exec_operation", time.Now().UTC())
		if err != nil || claims.WorkspaceID != f.teamOne || claims.UserID != account {
			t.Errorf("exec acts in %q as %q, %v; want the machine's team", claims.WorkspaceID, claims.UserID, err)
		}
		descriptor, err = f.service.SSHDescriptor(f.ctx, account, phoneID(session), f.machine, session, id+"_ssh")
		if err != nil {
			return err
		}
		claims, err = signer.VerifyCredential(descriptor.Auth.Token, "https://api.paperboat.test", "ssh_operation", time.Now().UTC())
		if err != nil || claims.WorkspaceID != f.teamOne || !slices.Contains(claims.Scopes, "ssh:operate") {
			t.Errorf("ssh acts in %q, %v; want the machine's team", claims.WorkspaceID, err)
		}
		return nil
	}
	terminal := "tm_destination_" + f.suffix
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state) VALUES($1,$2,$3,$4,$1,'open','running')`, terminal, f.machine, mate, f.teamOne)
	inTeam := workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne})
	check := func(when string) {
		t.Helper()
		if err := operate(mate, app); err != nil {
			t.Errorf("%s, a member: %v", when, err)
		}
		for _, ctx := range []context.Context{f.ctx, inTeam} {
			if got, err := f.service.SetTerminalSessionTransferDestination(ctx, mate, terminal, f.machine); err != nil || got.ID != f.machine {
				t.Errorf("%s, the terminal's destination = %q, %v", when, got.ID, err)
			}
			if got, err := f.service.TerminalSessionTransferDestination(ctx, mate, terminal); err != nil || got.ID != f.machine {
				t.Errorf("%s, read back = %q, %v", when, got.ID, err)
			}
		}
	}
	check("enroller in the team")
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	check("enroller left")
	enrollerApp, strangerApp := "tm_op_enroller_"+f.suffix, "tm_op_stranger_"+f.suffix
	addCLISession(t, f, enrollerApp, f.account, "app")
	addCLISession(t, f, strangerApp, stranger, "app")
	if err := operate(f.account, enrollerApp); !errors.Is(err, ErrNotFound) {
		t.Errorf("the enroller who left: %v, want not found", err)
	}
	if err := operate(stranger, strangerApp); !errors.Is(err, ErrNotFound) {
		t.Errorf("somebody of no team: %v, want not found", err)
	}
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal")
	if err := operate(mate, app); !errors.Is(err, ErrNotFound) {
		t.Errorf("a member without exec: %v, want not found", err)
	}
	if _, err := f.service.SetTerminalSessionTransferDestination(f.ctx, mate, terminal, f.machine); !errors.Is(err, ErrTransferDestinationInvalid) {
		t.Errorf("the terminal's destination without files: %v, want invalid", err)
	}
}
