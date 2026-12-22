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
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name,launch_cwd,desired_state,runtime_state) VALUES($1,$2,$3,'own','/workspace','open','running')`, own, f.machine, f.account)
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
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,launch_cwd,desired_state,runtime_state) VALUES($1,$2,$3,$4,'shared','/workspace','open','running')`, shared, f.machine, mate, f.teamOne)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, shared)
	})
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, shared, mate)
	exec(`INSERT INTO paperboat.team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, shared)
	open := func(pin workspace.Scope) error {
		pinned := auth.WithRecipe(workspace.WithPin(f.ctx, pin), recipe, "")
		descriptor, err := f.service.ConnectSharedTerminalSession(pinned, f.account, source, session, shared)
		if err == nil && !descriptor.Connectable {
			t.Fatalf("shared terminal: %s", descriptor.Reason)
		}
		return err
	}
	team := workspace.Scope{ID: f.teamOne, TeamID: f.teamOne}
	if err := open(team); err != nil {
		t.Fatalf("a recipe that reaches the machine's terminals: %v", err)
	}
	if err := open(workspace.Scope{ID: "personal"}); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Fatalf("a Personal recipe opened a team's terminal: %v", err)
	}
	exec(`DELETE FROM paperboat.recipe_reach_rules WHERE recipe_id=$1 AND action='terminal'`, recipe)
	if err := open(team); !errors.Is(err, auth.ErrOutsideReach) {
		t.Fatalf("a recipe without terminals in its reach opened a shared one: %v", err)
	}
}
