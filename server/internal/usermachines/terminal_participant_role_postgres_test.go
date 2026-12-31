package usermachines

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// The owner changes what one person in the terminal may do, whichever share lets them in; nobody else can, and nobody
// gets in or past the access policy by it.
func TestOwnerChangesAParticipantsRolePostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	mate := addTeammate(t, f)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	both, outsider, stranger := "pr_both_"+f.suffix, "pr_out_"+f.suffix, "pr_stranger_"+f.suffix
	exec(`INSERT INTO users(id,workos_subject,primary_email,email_verified,status) SELECT x,x,x||'@invalid.test',true,'active' FROM unnest($1::text[]) x`, []string{both, outsider, stranger})
	exec(`UPDATE users SET email_verified=true WHERE id=ANY($1)`, []string{f.account, mate})
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, both)
	shared, coded := "pr_shared_"+f.suffix, "pr_coded_"+f.suffix
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state,runtime_generation,last_runtime_sync_at)
SELECT x,$2,$3,$4,x,'open','running',1,now() FROM unnest($1::text[]) x`, []string{shared, coded}, f.machine, f.account, f.teamOne)
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM team_resource_bindings WHERE resource_id=ANY($1)`, `DELETE FROM team_members WHERE account_id=ANY($1)`, `DELETE FROM users WHERE id=ANY($1)`} {
			if _, err := f.store.SQL().ExecContext(context.Background(), query, []string{shared, both, outsider, stranger}); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, shared, f.account)
	exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, shared)
	exec(`UPDATE terminal_browser_access_policies SET audience='specific_emails',allowed_emails=$2 WHERE terminal_session_id=$1`, shared, []string{both + "@invalid.test", outsider + "@invalid.test"})
	code, err := f.service.SetTerminalCodeAccess(f.ctx, f.account, coded, TerminalCodeAccessMutation{Enabled: true, Role: TerminalBrowserRoleViewer, ExpiresInSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	var guests [2]TerminalGuestSession
	for i := range guests {
		if guests[i], err = f.service.JoinTerminalWithCode(f.ctx, coded, code.Code, "Guest", ""); err != nil {
			t.Fatal(err)
		}
	}
	const watch, types = TerminalBrowserRoleViewer, TerminalBrowserRoleInteractive
	set := func(account, session, target string, role TerminalBrowserRole) error {
		_, err := f.service.SetTerminalParticipantRole(f.ctx, account, session, target, role, true)
		return err
	}
	native := func(account string) (role string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(terminal_session_role($1,$2),'none')`, account, shared).Scan(&role); err != nil {
			t.Fatal(err)
		}
		return role
	}
	browser := func(account string) string {
		t.Helper()
		decision, err := f.service.ResolveTerminalBrowserRole(f.ctx, account, shared)
		if err != nil {
			t.Fatal(err)
		}
		return string(decision.Role)
	}
	guest := func(i int) string {
		t.Helper()
		decision, err := f.service.ResolveTerminalGuestRole(f.ctx, guests[i].ID, coded)
		if err != nil {
			t.Fatal(err)
		}
		return string(decision.Role)
	}
	want := func(when, native1, native2, browser1, browser2, guest1, guest2 string) {
		t.Helper()
		got := [6]string{native(mate), native(both), browser(both), browser(outsider), guest(0), guest(1)}
		if wanted := [6]string{native1, native2, browser1, browser2, guest1, guest2}; got != wanted {
			t.Errorf("%s: roles %v, want %v", when, got, wanted)
		}
	}
	want("as shared", "viewer", "viewer", "viewer", "viewer", "viewer", "viewer")
	for _, one := range [][2]string{{shared, mate}, {shared, both}, {shared, outsider}, {coded, guests[0].ID}} {
		if err := set(f.account, one[0], one[1], types); err != nil {
			t.Fatalf("let %s type: %v", one[1], err)
		}
	}
	want("they may type", "interactive", "interactive", "interactive", "interactive", "interactive", "viewer")

	// A lowered role ends the connection that could type.
	exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,capabilities,operation_id,expires_at,team_id,terminal_session_id,terminal_role,terminal_grant_generation,terminal_binding_generation,terminal_membership_generation,terminal_team_generation)
VALUES('control_plane_signed',$1,$2,$3,$4,$1,'https://machine.invalid',$1,ARRAY[]::text[],$5,now()+interval '5 minutes',$6,$5,'interactive',1,1,1,1)`, "pr_live_"+f.suffix, f.machine, both, "env_"+f.suffix, shared, f.teamOne)
	for _, one := range [][2]string{{shared, both}, {coded, guests[0].ID}} {
		if err := set(f.account, one[0], one[1], watch); err != nil {
			t.Fatalf("let %s only watch: %v", one[1], err)
		}
	}
	want("two only watch again, by every share", "interactive", "viewer", "viewer", "interactive", "viewer", "viewer")
	var state string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT state FROM user_machine_access_sessions WHERE id=$1`, "pr_live_"+f.suffix).Scan(&state); err != nil || state != "revoked" {
		t.Errorf("the connection that could type is %q: %v", state, err)
	}

	refused := func(what string, got, wanted error) {
		t.Helper()
		if !errors.Is(got, wanted) {
			t.Errorf("%s: %v, want %v", what, got, wanted)
		}
	}
	refused("a participant raises themselves", set(both, shared, both, types), ErrTerminalSessionNotFound)
	refused("a participant lowers another", set(outsider, shared, mate, watch), ErrTerminalSessionNotFound)
	refused("a stranger", set(stranger, shared, both, types), ErrTerminalSessionNotFound)
	refused("a guest's session as the actor", set(guests[0].ID, coded, guests[0].ID, types), ErrTerminalSessionNotFound)
	refused("the role owner", set(f.account, shared, both, TerminalBrowserRoleOwner), ErrTerminalBrowserPolicyInvalid)
	_, err = f.service.SetTerminalParticipantRole(f.ctx, f.account, shared, both, types, false)
	refused("typing without a yes", err, ErrTerminalBrowserInteractionConfirmationRequired)
	refused("the owner's own role", set(f.account, shared, f.account, watch), ErrTerminalParticipantGone)
	refused("somebody it is not shared with", set(f.account, shared, stranger, types), ErrTerminalParticipantGone)
	refused("a guest of another terminal", set(f.account, shared, guests[0].ID, types), ErrTerminalParticipantGone)
	exec(`INSERT INTO workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{}','x')`, f.account)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM workspace_policies WHERE owner_account=$1`, f.account)
	})
	exec(`INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports) SELECT id,0,true,'all','','all_machines','','terminal_control',int4range(1,65536) FROM workspace_policies WHERE owner_account=$1`, f.account)
	refused("typing the policy forbids", set(f.account, shared, both, types), ErrTerminalRoleHeldByPolicy)
	refused("a guest typing the policy forbids", set(f.account, coded, guests[1].ID, types), ErrTerminalRoleHeldByPolicy)
	exec(`DELETE FROM workspace_policies WHERE owner_account=$1`, f.account)
	want("refusals change nothing", "interactive", "viewer", "viewer", "interactive", "viewer", "viewer")

	if _, err := f.service.RemoveTerminalParticipant(f.ctx, f.account, shared, mate, "op-"+f.suffix, currentGeneration(t, f, shared)); err != nil {
		t.Fatal(err)
	}
	refused("somebody who was removed", set(f.account, shared, mate, types), ErrTerminalParticipantGone)
	exec(`UPDATE terminal_guest_sessions SET created_at=now()-interval '1 minute',expires_at=now()-interval '1 second' WHERE terminal_session_id=$1`, coded)
	refused("a guest whose code has expired", set(f.account, coded, guests[1].ID, types), ErrTerminalGuestCodeExpired)
	exec(`UPDATE user_machine_terminal_sessions SET desired_state='closed',runtime_state='closed' WHERE id=$1`, shared)
	refused("a terminal that has ended", set(f.account, shared, outsider, watch), ErrTerminalSessionEnded)
	if _, err := teams.NewService(f.store).ResolveTerminalSession(f.ctx, mate, shared); !errors.Is(err, teams.ErrNotFound) {
		t.Errorf("a removed person is back in: %v", err)
	}
}

func currentGeneration(t *testing.T, f workspaceMachineFixture, session string) uint64 {
	t.Helper()
	item, err := f.service.TerminalSessionSharing(f.ctx, f.account, session)
	if err != nil {
		t.Fatal(err)
	}
	return item.Sharing.Generation
}
