package usermachines

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// A terminal connect carries only what the request's own credential covers, whatever its person may do.
func TestTerminalConnectIsHeldToTheCredentialPostgres(t *testing.T) {
	f, source, _ := newWorkspaceDescriptorFixture(t)
	ctx, recipe, session := sdkSession(t, f, "terminal")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	allow := func(capability string) {
		t.Helper()
		exec(`INSERT INTO paperboat.recipe_reach_rules(recipe_id,entry,target_kind,target_id,action,ports) VALUES($1,1,'machine',$2,$3,'[5432,5433)')`, recipe, f.machine, capability)
	}

	own := "tc_own_" + f.suffix
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,desired_state,runtime_state) VALUES($1,$2,$3,'own','open','running')`, own, f.machine, f.account)
	connect := func(want string) {
		t.Helper()
		descriptor, err := f.service.ConnectTerminalSession(ctx, f.account, source, f.machine, session, own)
		if err != nil || !descriptor.Connectable {
			t.Fatalf("connect: %v %s", err, descriptor.Reason)
		}
		var capabilities string
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT array_to_string(capabilities,',') FROM paperboat.user_machine_access_sessions WHERE id=$1`, descriptor.Terminal.Auth.AccessSessionID).Scan(&capabilities); err != nil {
			t.Fatal(err)
		}
		if files := descriptor.FileTransfer != nil; capabilities != want || files != (want == "terminal,files") {
			t.Fatalf("a recipe that reaches %q got %q, file credential %v", want, capabilities, files)
		}
	}
	connect("terminal")
	allow("files")
	connect("terminal,files")

	// A teammate's terminal, shared with the whole team.
	mate, shared := addTeammate(t, f), "tc_shared_"+f.suffix
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state) VALUES($1,$2,$3,$4,'shared','open','running')`, shared, f.machine, mate, f.teamOne)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, shared)
	})
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, shared, mate)
	exec(`INSERT INTO paperboat.team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, shared)
	from := source
	open := func(pin workspace.Scope) error {
		pinned := auth.WithRecipe(workspace.WithPin(f.ctx, pin), recipe, "")
		descriptor, err := f.service.ConnectSharedTerminalSession(pinned, f.account, from, session, shared)
		if err == nil && !descriptor.Connectable {
			t.Fatalf("shared terminal: %s", descriptor.Reason)
		}
		return err
	}
	// What the terminals show, and the names of files sent to the machine, are held to the same reach.
	exec(`INSERT INTO paperboat.team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_manifest,file_count,total_bytes,status,decision_kind,policy_generation,expires_at,sealed_keys,writer_public)
 VALUES($1,$1,$4,$5,$2,$6,$3,$1,repeat('0',64),decode(repeat('01',61),'hex'),1,1,'pending','manual',1,now()+interval '1 hour',jsonb_build_object($3::text,'AQ=='),decode(repeat('02',32),'hex'))`, "tc_files_"+f.suffix, f.account, f.machine, f.teamOne, mate, source)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_inbox_requests WHERE request_id=$1`, "tc_files_"+f.suffix)
	})
	details := func(id string) (grants, access int) {
		t.Helper()
		pinned := auth.WithRecipe(workspace.WithPin(f.ctx, workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}), recipe, "")
		out, err := f.service.TerminalDetailGrants(pinned, TerminalViewer{AccountID: f.account, CLIClientSessionID: session, SourceMachineID: source}, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.user_machine_access_sessions WHERE cli_client_session_id=$1 AND terminal_session_id=$2`, session, id).Scan(&access); err != nil {
			t.Fatal(err)
		}
		return len(out), access
	}
	files := func() int {
		t.Helper()
		out, err := f.service.FileListGrants(auth.WithRecipe(f.ctx, recipe, ""), f.account, []string{"tc_files_" + f.suffix})
		if err != nil {
			t.Fatal(err)
		}
		return len(out)
	}
	if grants, access := details(shared); grants != 1 || access != 1 || files() != 1 {
		t.Fatalf("within the reach: %d terminal grants, %d access sessions, %d file grants", grants, access, files())
	}
	exec(`DELETE FROM paperboat.user_machine_access_sessions WHERE terminal_session_id=$1`, shared)
	team := workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}
	// The team's owner opens it without the SSO sign-in the team requires: allowed, and recorded.
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, f.teamOne, mate)
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.teamOne)
	if err := open(team); err != nil {
		t.Fatalf("a recipe that reaches the machine's terminals: %v", err)
	}
	var bypassed int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND actor_user_id=$2 AND event_type='sso.bypassed'`, f.teamOne, f.account).Scan(&bypassed); err != nil || bypassed != 1 {
		t.Fatalf("%d records of the access without SSO, %v, want 1", bypassed, err)
	}
	// Their files from a teammate are not named while a sign-in is due, which it never is for the owner.
	if files() != 1 {
		t.Fatal("the team's owner lost the names of the files sent to them")
	}
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, mate)
	if got := files(); got != 0 {
		t.Fatalf("%d file grants with the SSO sign-in due", got)
	}
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, f.account)
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, f.teamOne)
	// From a machine of the team that the teammate added, and not from the teammate's own.
	from = "tc_team_source_" + f.suffix
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,'env_'||$1,'linux','amd64','/workspace','online','occupied',true,$3)`, from, mate, f.teamOne)
	exec(`UPDATE paperboat.cli_client_sessions SET user_machine_id=$2 WHERE id=$1`, session, from)
	if err := open(team); err != nil {
		t.Errorf("from the team's machine a teammate added: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, from)
	if err := open(team); err == nil {
		t.Error("a teammate's own machine was a source")
	}
	exec(`UPDATE paperboat.cli_client_sessions SET user_machine_id=$2 WHERE id=$1`, session, source)
	exec(`DELETE FROM paperboat.user_machine_access_sessions WHERE terminal_session_id=$1`, shared)
	exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, from)
	from = source
	if err := open(workspace.Scope{ID: "personal"}); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a Personal recipe opened a team's terminal: %v", err)
	}
	exec(`DELETE FROM paperboat.recipe_reach_rules WHERE recipe_id=$1 AND action='terminal'`, recipe)
	if err := open(team); !errors.Is(err, auth.ErrOutsideReach) {
		t.Fatalf("a recipe without terminals in its reach opened a shared one: %v", err)
	}
	exec(`DELETE FROM paperboat.user_machine_access_sessions WHERE terminal_session_id=$1`, shared)
	exec(`DELETE FROM paperboat.recipe_reach_rules WHERE recipe_id=$1 AND action='files'`, recipe)
	if grants, access := details(shared); grants != 0 || access != 0 || files() != 0 {
		t.Fatalf("outside the reach: %d terminal grants, %d access sessions, %d file grants", grants, access, files())
	}
}
