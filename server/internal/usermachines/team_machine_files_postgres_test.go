package usermachines

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Files on a team's machine follow the team's files grant, not who enrolled it: a member sends straight to it, reads the
// names of their own sends there and pastes files in its terminal, also after the enroller left the team.
func TestFilesOnATeamsMachineFollowTheTeamPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	mate, keeper, app, enrollerApp, request := addTeammate(t, f), "tm_keeper_"+f.suffix, "tm_app_"+f.suffix, "tm_enroller_"+f.suffix, "tm_files_"+f.suffix
	addCLISession(t, f, app, mate, "app")
	addCLISession(t, f, enrollerApp, f.account, "app")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(context.WithoutCancel(f.ctx), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, keeper)
	exec(`UPDATE paperboat.billing_workspaces SET quantity=5 WHERE team_id=$1`, f.teamOne)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.teamOne, keeper)
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, keeper)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.teamOne)
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`, f.machine)
		exec(`DELETE FROM paperboat.team_inbox_requests WHERE request_id=$1`, request)
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
		exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, f.account)
		exec(`DELETE FROM paperboat.team_members WHERE account_id=$1`, keeper)
		exec(`DELETE FROM paperboat.users WHERE id=$1`, keeper)
	})
	send := func(account, session string) error {
		_, err := f.service.FileTransferDescriptor(f.ctx, account, phoneID(session), f.machine, session, "", TransferIntent{Mode: "automatic", DeclaredBytes: 1})
		return err
	}
	names := func(account string) int {
		t.Helper()
		grants, err := f.service.FileListGrants(f.ctx, account, []string{request})
		if err != nil {
			t.Fatal(err)
		}
		return len(grants)
	}

	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal", "files")
	if _, err := f.service.ResolveMachineChannel(f.ctx, mate, f.machine); !errors.Is(err, ErrNotFound) {
		t.Errorf("channel of a member without a send there: %v, want not found", err)
	}
	exec(`INSERT INTO paperboat.team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_manifest,file_count,total_bytes,status,decision_kind,policy_generation,expires_at,sealed_keys,writer_public)
 VALUES($1,$1,$2,$3,$3,$4,$5,$1,repeat('0',64),decode(repeat('01',61),'hex'),1,1,'approved','manual',1,now()+interval '1 hour',jsonb_build_object($5::text,'AQ=='),decode(repeat('02',32),'hex'))`, request, f.teamOne, mate, phoneID(app), f.machine)
	check := func(when string) {
		t.Helper()
		if err := send(mate, app); err != nil {
			t.Errorf("%s, a member with files sends: %v", when, err)
		}
		if got := names(mate); got != 1 {
			t.Errorf("%s, names of the member's own send: %d grants, want 1", when, got)
		}
		if channel, err := f.service.ResolveMachineChannel(f.ctx, mate, f.machine); err != nil || channel.Inbox {
			t.Errorf("%s, channel for the names = %+v, %v; want one without the Inbox", when, channel, err)
		}
		if names(keeper) != 0 || names(f.account) != 0 {
			t.Errorf("%s, somebody who took no part was given the names", when)
		}
	}
	check("enroller in the team")
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	check("enroller left")
	if err := send(f.account, enrollerApp); !errors.Is(err, ErrNotFound) {
		t.Errorf("the enroller who left sends: %v, want not found", err)
	}

	for name, ctx := range map[string]context.Context{"team chosen": workspace.WithContext(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}), "no workspace chosen": f.ctx} {
		for _, files := range []bool{true, false} {
			grants, want := []string{"terminal"}, "terminal"
			if files {
				grants, want = []string{"terminal", "files", "private_access"}, "terminal,files"
			}
			teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", grants...)
			terminal := "tm_" + strings.NewReplacer(" ", "_", ",", "_").Replace(want+"_"+name) + "_" + f.suffix
			exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state) VALUES($1,$2,$3,$4,$1,'open','running')`, terminal, f.machine, mate, f.teamOne)
			descriptor, err := f.service.ConnectTerminalSession(ctx, mate, "", f.machine, app, terminal)
			if err != nil || !descriptor.Connectable {
				t.Fatalf("%s, %v: connect %q %v", name, grants, descriptor.Reason, err)
			}
			var capabilities string
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT array_to_string(capabilities,',') FROM paperboat.user_machine_access_sessions WHERE id=$1`, descriptor.Terminal.Auth.AccessSessionID).Scan(&capabilities); err != nil {
				t.Fatal(err)
			}
			if capabilities != want || (descriptor.FileTransfer != nil) != files {
				t.Errorf("%s, %v: session has %q, file credential %v", name, grants, capabilities, descriptor.FileTransfer != nil)
			}
		}
	}
	if err := send(mate, app); !errors.Is(err, ErrNotFound) {
		t.Errorf("send without the files grant: %v, want not found", err)
	}
	if got := names(mate); got != 0 {
		t.Errorf("names without the files grant: %d", got)
	}
}
