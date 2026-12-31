package usermachines

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// The access policy says who watches (terminal_watch) and who types (terminal_control) in terminals others opened, for
// pb and the app (terminal_session_role), the browser and people with a code alike, also for those already in. What it
// does not say stays the opener's, and the opener keeps their own terminal.
func TestAccessPolicyDecidesSharedTerminalsPostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	dev := addTeammate(t, f)
	other, outsider := "tp_other_"+f.suffix, "tp_out_"+f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) SELECT x,x,x||'@invalid.test','active' FROM unnest($1::text[]) x`, []string{other, outsider})
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM team_members WHERE account_id=ANY($1)`, `DELETE FROM users WHERE id=ANY($1)`} {
			if _, err := f.store.SQL().ExecContext(context.Background(), query, []string{other, outsider}); err != nil {
				t.Error(err)
			}
		}
	})
	exec(`UPDATE users SET email_verified=true WHERE id=ANY($1)`, []string{f.account, dev, other, outsider})
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, other)
	exec(`UPDATE user_machines SET alias='box' WHERE id=$1`, f.machine)

	native, browser, named, private := "tp_native_"+f.suffix, "tp_browser_"+f.suffix, "tp_named_"+f.suffix, "tp_private_"+f.suffix
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state,runtime_generation)
SELECT x,$2,$3,$4,x,'open','running',1 FROM unnest($1::text[]) x`, []string{native, browser, named, private}, f.machine, f.account, f.teamOne)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM team_resource_bindings WHERE resource_id=$1`, native)
	})
	exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, native, f.account)
	exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, native)
	exec(`UPDATE terminal_browser_access_policies SET audience='team',team_id=$2 WHERE terminal_session_id=$1`, browser, f.teamOne)
	exec(`UPDATE terminal_browser_access_policies SET audience='specific_emails',allowed_emails=$2,interactive_emails=$2 WHERE terminal_session_id=$1`, named, []string{other + "@invalid.test", outsider + "@invalid.test"})
	code, err := f.service.SetTerminalCodeAccess(f.ctx, f.account, private, TerminalCodeAccessMutation{Enabled: true, Role: TerminalBrowserRoleInteractive, ExpiresInSeconds: 3600, ConfirmInteractiveAccess: true})
	if err != nil {
		t.Fatal(err)
	}
	guest, err := f.service.JoinTerminalWithCode(f.ctx, private, code.Code, "Guest", "")
	if err != nil {
		t.Fatal(err)
	}

	tags := `"tags": {"tag:testing": ["machine:box"]}, `
	save := func(workspace, rules string, settings ...string) {
		t.Helper()
		service := teams.NewService(f.store)
		cur, err := service.Policy(f.ctx, f.account, workspace, 0)
		if err != nil {
			t.Fatal(err)
		}
		groups := `"groups": {"group:devs": ["user:` + dev + `@invalid.test"]}, `
		if workspace == "personal" {
			groups = ""
		}
		in := teams.PolicySaveRequest{ExpectedVersion: cur.Version, Policy: `{` + strings.Join(settings, "") + groups + tags + `"rules": [` + rules + `]}`}
		_, err = service.SavePolicy(f.ctx, f.account, workspace, in)
		var changes *teams.PolicyUnconfirmedError
		if errors.As(err, &changes) {
			in.Confirm = changes.Confirm
			_, err = service.SavePolicy(f.ctx, f.account, workspace, in)
		}
		if err != nil {
			t.Fatalf("%s: %v", rules, err)
		}
	}
	const opens = `{"src": ["*"], "dst": ["machine:*"], "allow": ["terminal"]}`
	role := func(account, session string) string {
		t.Helper()
		if session == native {
			var out string
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(terminal_session_role($1,$2),'none')`, account, session).Scan(&out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		var decision TerminalBrowserDecision
		var err error
		if account == guest.ID {
			decision, err = f.service.ResolveTerminalGuestRole(f.ctx, guest.ID, session)
		} else {
			decision, err = f.service.ResolveTerminalBrowserRole(f.ctx, account, session)
		}
		if errors.Is(err, ErrTerminalSessionNotFound) {
			return "none"
		} else if err != nil {
			t.Fatal(err)
		}
		return string(decision.Role)
	}
	// want holds the roles of dev and other in the two terminals shared with the team, of other and the outsider in the
	// one shared by address, and of the guest with the code.
	check := func(when, want string) {
		t.Helper()
		got := strings.Join([]string{role(dev, native), role(dev, browser), role(other, native), role(other, browser),
			role(other, named), role(outsider, named), role(guest.ID, private)}, " ")
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", when, got, want)
		}
		for _, session := range []string{native, browser, named, private} {
			if r := role(f.account, session); r != "owner" {
				t.Errorf("%s: the opener is %s in %s", when, r, session)
			}
		}
		for _, session := range []string{named, private} {
			if r := role(dev, session); r != "none" {
				t.Errorf("%s: dev is %s in %s, which is not shared with them", when, r, session)
			}
		}
		// The list shows what each may open, with that role, and counts nothing else.
		items, total, err := f.service.TerminalSessionInventory(f.ctx, other, InventoryOptions{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		open := 0
		for _, session := range []string{native, browser, named} {
			if role(other, session) != "none" {
				open++
			}
		}
		if len(items) != open || total != open {
			t.Errorf("%s: %d terminals listed, a count of %d, want %d", when, len(items), total, open)
		}
		for _, item := range items {
			if want := role(other, item.ID); item.Role != want {
				t.Errorf("%s: %s is listed as %s, want %s", when, item.ID, item.Role, want)
			}
		}
	}
	live := func(id string) {
		t.Helper()
		exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,capabilities,operation_id,expires_at,team_id,terminal_session_id,terminal_role,terminal_grant_generation,terminal_binding_generation,terminal_membership_generation,terminal_team_generation)
SELECT 'control_plane_signed',$1,$2,$3,$4,$1,'https://machine.invalid',$1,ARRAY[]::text[],$5,now()+interval '5 minutes',$6,$5,terminal_session_role($3,$5),1,1,1,1`, id, f.machine, dev, "env_"+f.suffix, native, f.teamOne)
	}
	ended := func(when, id string) {
		t.Helper()
		var state string
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT state FROM user_machine_access_sessions WHERE id=$1`, id).Scan(&state); err != nil || state != "revoked" {
			t.Errorf("%s: the open connection is %q (%v), want revoked", when, state, err)
		}
	}

	const asShared = "viewer viewer viewer viewer interactive interactive interactive"
	save(f.teamOne, opens)
	check("no rule", asShared)
	save(f.teamOne, opens+`, {"src": ["*"], "dst": ["machine:*"], "allow": ["*"]}`)
	check(`allow "*"`, asShared)

	save(f.teamOne, opens+`, {"src": ["group:devs"], "dst": ["tag:testing"], "allow": ["terminal_control"]}`)
	check("devs may type", "interactive interactive viewer viewer interactive interactive interactive")
	live("tp_a_" + f.suffix)
	save(f.teamOne, opens)
	check("devs may type no more", asShared)
	ended("devs may type no more", "tp_a_"+f.suffix)

	// Somebody the opener took out of the terminal stays out, and one shared with a single member is not the team's.
	save(f.teamOne, opens+`, {"src": ["*"], "dst": ["machine:*"], "allow": ["terminal_control"]}`)
	exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,account_id,role,active) VALUES($1,$2,'selected_member',$3,'viewer',false)`, f.teamOne, native, other)
	if r := role(other, native); r != "none" {
		t.Errorf("a removed participant is %s", r)
	}
	exec(`UPDATE team_terminal_session_grants SET active=true WHERE terminal_session_id=$1 AND audience='selected_member'`, native)
	exec(`UPDATE team_terminal_session_grants SET active=false WHERE terminal_session_id=$1 AND audience='all_members'`, native)
	if o, d := role(other, native), role(dev, native); o != "viewer" || d != "none" {
		t.Errorf("shared with one member alone: that one is %s and another %s, want viewer and none", o, d)
	}
	exec(`DELETE FROM team_terminal_session_grants WHERE terminal_session_id=$1 AND audience='selected_member'`, native)
	exec(`UPDATE team_terminal_session_grants SET active=true WHERE terminal_session_id=$1`, native)

	save(f.teamOne, opens+`, {"src": ["*"], "dst": ["tag:testing"], "allow": ["terminal_control"]}, {"src": ["user:`+other+`@invalid.test"], "dst": ["machine:*"], "deny": ["terminal_control"]}`)
	check("other may not type", "interactive interactive viewer viewer viewer interactive interactive")
	save(f.teamOne, opens+`, {"src": ["*"], "dst": ["machine:*"], "deny": ["terminal_control"]}`)
	check("nobody may type", "viewer viewer viewer viewer viewer viewer viewer")

	live("tp_b_" + f.suffix)
	save(f.teamOne, opens+`, {"src": ["*"], "dst": ["machine:*"], "deny": ["terminal_watch"]}`)
	check("nobody may watch", "none none none none none none none")
	ended("nobody may watch", "tp_b_"+f.suffix)
	if _, err := f.service.JoinTerminalWithCode(f.ctx, private, code.Code, "Late", ""); !errors.Is(err, ErrTerminalCodeInvalid) {
		t.Errorf("the code still lets people in: %v", err)
	}

	// The machine's home policy, its owner's personal one, holds in the team; its rules for everybody hold for guests.
	save(f.teamOne, opens+`, {"src": ["group:devs"], "dst": ["machine:*"], "allow": ["terminal_control"]}`)
	save("personal", `{"src": ["*"], "dst": ["machine:box"], "deny": ["terminal_control"]}`)
	check("the home policy lets nobody type", "viewer viewer viewer viewer viewer viewer viewer")
	save("personal", "")

	// terminal_sharing: whom a terminal may be shared with at all, also what is shared already.
	set := func(session, audience string) error {
		t.Helper()
		cur, err := f.service.TerminalBrowserAccessPolicy(f.ctx, f.account, session)
		if err != nil {
			t.Fatal(err)
		}
		in := TerminalBrowserAccessPolicyMutation{ExpectedGeneration: cur.Generation, Audience: audience}
		if audience == "team" {
			in.TeamID = f.teamOne
		} else if audience == "specific_emails" {
			in.AllowedEmails = []string{dev + "@invalid.test"}
		}
		_, err = f.service.SetTerminalBrowserAccessPolicy(f.ctx, f.account, session, in)
		return err
	}
	setCode := func() error {
		t.Helper()
		cur, err := f.service.TerminalCodeAccess(f.ctx, f.account, native)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.service.SetTerminalCodeAccess(f.ctx, f.account, native, TerminalCodeAccessMutation{ExpectedGeneration: cur.Generation, Enabled: true, Reset: true, Role: TerminalBrowserRoleViewer, ExpiresInSeconds: 3600})
		return err
	}
	share := func() error {
		return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			return teams.CheckTerminalSharingTx(ctx, tx, native, f.teamOne, false)
		})
	}
	save(f.teamOne, opens, `"terminal_sharing": "emails", `)
	check("only people who sign in", "viewer viewer viewer viewer interactive interactive none")
	if err := setCode(); !errors.Is(err, teams.ErrTerminalSharingRefused) {
		t.Errorf("a code with emails only: %v", err)
	}
	if err := errors.Join(share(), set(private, "specific_emails"), set(private, "owner")); err != nil {
		t.Errorf("sharing with people who sign in: %v", err)
	}
	live("tp_c_" + f.suffix)
	save(f.teamOne, opens, `"terminal_sharing": "off", `)
	check("no sharing", "none none none none none none none")
	ended("no sharing", "tp_c_"+f.suffix)
	for what, err := range map[string]error{"code": setCode(), "team": set(private, "team"), "addresses": set(private, "specific_emails"), "team in pb": share()} {
		if !errors.Is(err, teams.ErrTerminalSharingRefused) {
			t.Errorf("sharing by %s while it is off: %v", what, err)
		}
	}
	if err := set(browser, "owner"); err != nil {
		t.Errorf("stop sharing while it is off: %v", err)
	}
	save(f.teamOne, opens)
	save("personal", "", `"terminal_sharing": "off", `)
	if r := role(dev, native); r != "viewer" {
		t.Errorf("the personal setting reaches a terminal of the team: %s", r)
	}
	exec(`UPDATE user_machine_terminal_sessions SET owner_team_id=NULL WHERE id=$1`, named)
	if r := role(other, named); r != "none" {
		t.Errorf("a personal terminal with sharing off is open to a named person as %s", r)
	}
	exec(`UPDATE user_machine_terminal_sessions SET owner_team_id=$2 WHERE id=$1`, named, f.teamOne)
	save("personal", "")

	// A team's setting holds for a personal terminal shared with it, on a machine that is not in the team, for everybody in
	// it at once; and nobody learns the setting of a team they are not in.
	exec(`UPDATE user_machine_terminal_sessions SET owner_team_id=NULL WHERE id=ANY($1)`, []string{native, private})
	exec(`UPDATE team_resource_bindings SET active=false WHERE team_id=$1 AND resource_kind='machine'`, f.teamOne)
	live("tp_d_" + f.suffix)
	inTeam := tags
	tags = "" // the machine is not in the team now, so its file cannot name it
	save(f.teamOne, opens, `"terminal_sharing": "off", `)
	tags = inTeam
	if r := role(dev, native); r != "none" {
		t.Errorf("a personal terminal shared with a team that allows no sharing is open as %s", r)
	}
	ended("a personal terminal of a team that allows no sharing", "tp_d_"+f.suffix)
	if err := setCode(); !errors.Is(err, teams.ErrTerminalSharingRefused) {
		t.Errorf("a code for a terminal shared with that team: %v", err)
	}
	exec(`UPDATE team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	if err := set(private, "team"); !errors.Is(err, ErrTerminalSessionNotFound) {
		t.Errorf("sharing with a team one is not in: %v", err)
	}
	exec(`UPDATE team_members SET active=true WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	exec(`UPDATE team_resource_bindings SET active=true WHERE team_id=$1 AND resource_kind='machine'`, f.teamOne)
	exec(`UPDATE user_machine_terminal_sessions SET owner_team_id=$2 WHERE id=ANY($1)`, []string{native, private}, f.teamOne)

	// What the opener's share dialog says of it.
	says := func(when, session string, want TerminalWorkspacePolicy) {
		t.Helper()
		got, err := f.service.TerminalBrowserAccessPolicy(f.ctx, f.account, session)
		if err != nil || !reflect.DeepEqual(got.WorkspacePolicy, want) {
			t.Errorf("%s: %+v %v, want %+v", when, got.WorkspacePolicy, err, want)
		}
	}
	exec(`UPDATE terminal_browser_access_policies SET allowed_emails=$2 WHERE terminal_session_id=$1`, named, []string{other + "@invalid.test", "*@company.test", outsider + "@invalid.test"})
	save(f.teamOne, opens)
	says("no rule", named, TerminalWorkspacePolicy{Sharing: "anyone", CanType: []string{}, People: map[string]string{}, Undecided: []string{}})
	save(f.teamOne, opens+`, {"src": ["group:devs", "role:admin"], "dst": ["tag:testing"], "allow": ["terminal_control"]},
		{"src": ["user:`+other+`@invalid.test"], "dst": ["machine:*"], "deny": ["terminal_control"]}`, `"terminal_sharing": "emails", `)
	says("devs type, other does not", named, TerminalWorkspacePolicy{Sharing: "emails", CanType: []string{"group:devs"}, People: map[string]string{other + "@invalid.test": "viewer"}, Undecided: []string{"*@company.test", outsider + "@invalid.test"}})
	save(f.teamOne, opens+`, {"src": ["group:devs"], "dst": ["machine:*"], "allow": ["terminal_control"]}, {"src": ["role:member"], "dst": ["machine:*"], "deny": ["terminal_control"]}`)
	says("a wider deny", browser, TerminalWorkspacePolicy{Sharing: "anyone", CanType: []string{}, People: map[string]string{}, Undecided: []string{}})
	save(f.teamOne, opens+`, {"src": ["group:devs"], "dst": ["machine:*"], "allow": ["terminal_control"]}, {"src": ["*"], "dst": ["machine:*"], "deny": ["terminal_control"]}`)
	says("nobody types", named, TerminalWorkspacePolicy{Sharing: "anyone", CanType: []string{}, Everyone: "viewer", People: map[string]string{}, Undecided: []string{}})
}
