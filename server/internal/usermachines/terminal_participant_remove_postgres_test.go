package usermachines

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// sharedTerminalFixture is a terminal of f.account shared with f.teamOne to watch, and with addresses to watch in a
// browser. mate and both are in the team; both and outsider are among the addresses.
type sharedTerminalFixture struct {
	workspaceMachineFixture
	id, mate, both, outsider string
	exec                     func(string, ...any)
}

func newSharedTerminalFixture(t *testing.T) sharedTerminalFixture {
	t.Helper()
	f := sharedTerminalFixture{workspaceMachineFixture: newWorkspaceMachineFixture(t)}
	f.exec = func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	f.mate = addTeammate(t, f.workspaceMachineFixture)
	f.id, f.both, f.outsider = "rm_shared_"+f.suffix, "rm_both_"+f.suffix, "rm_out_"+f.suffix
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,email_verified,status) SELECT x,x,x||'@invalid.test',true,'active' FROM unnest($1::text[]) x`, []string{f.both, f.outsider})
	f.exec(`UPDATE users SET email_verified=true WHERE id=ANY($1)`, []string{f.account, f.mate})
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, f.both)
	f.exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state,runtime_generation,last_runtime_sync_at)
VALUES($1,$2,$3,$4,$1,'open','running',1,now())`, f.id, f.machine, f.account, f.teamOne)
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM team_resource_bindings WHERE resource_id=ANY($1)`, `DELETE FROM team_members WHERE account_id=ANY($1)`, `DELETE FROM users WHERE id=ANY($1)`} {
			if _, err := f.store.SQL().ExecContext(context.Background(), query, []string{f.id, f.both, f.outsider}); err != nil {
				t.Error(err)
			}
		}
	})
	f.exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,1)`, f.teamOne, f.id, f.account)
	f.exec(`INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members','viewer',true)`, f.teamOne, f.id)
	f.share("specific_emails", "", f.both+"@invalid.test", f.outsider+"@invalid.test")
	return f
}

func (f sharedTerminalFixture) share(audience, team string, allowed ...string) {
	f.exec(`UPDATE terminal_browser_access_policies SET audience=$2,team_id=nullif($3,''),allowed_emails=coalesce($4::text[],'{}'),interactive_emails='{}',generation=generation+1 WHERE terminal_session_id=$1`, f.id, audience, team, allowed)
}

// roles are what the person may do by the team's share and in a browser.
func (f sharedTerminalFixture) roles(t *testing.T, account string) [2]string {
	t.Helper()
	var native string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(terminal_session_role($1,$2),'none')`, account, f.id).Scan(&native); err != nil {
		t.Fatal(err)
	}
	decision, err := f.service.ResolveTerminalBrowserRole(f.ctx, account, f.id)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return [2]string{native, "none"}
	} else if err != nil {
		t.Fatal(err)
	}
	return [2]string{native, string(decision.Role)}
}

func (f sharedTerminalFixture) code(t *testing.T, role TerminalBrowserRole) TerminalCodeAccess {
	t.Helper()
	read, err := f.service.TerminalCodeAccess(f.ctx, f.account, f.id)
	if err != nil {
		t.Fatal(err)
	}
	code, err := f.service.SetTerminalCodeAccess(f.ctx, f.account, f.id, TerminalCodeAccessMutation{ExpectedGeneration: read.Generation, Enabled: true, Reset: true, Role: role, ExpiresInSeconds: 3600, ConfirmInteractiveAccess: true})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (f sharedTerminalFixture) join(t *testing.T, code TerminalCodeAccess) TerminalGuestSession {
	t.Helper()
	guest, err := f.service.JoinTerminalWithCode(f.ctx, f.id, code.Code, "Guest", "")
	if err != nil {
		t.Fatal(err)
	}
	return guest
}

func (f sharedTerminalFixture) guestRole(t *testing.T, guest TerminalGuestSession) string {
	t.Helper()
	decision, err := f.service.ResolveTerminalGuestRole(f.ctx, guest.ID, f.id)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return "none"
	} else if err != nil {
		t.Fatal(err)
	}
	return string(decision.Role)
}

func (f sharedTerminalFixture) remove(t *testing.T, target string) error {
	t.Helper()
	_, err := f.service.RemoveTerminalParticipant(f.ctx, f.account, f.id, target, newID("operation"), currentGeneration(t, f.workspaceMachineFixture, f.id))
	return err
}

func (f sharedTerminalFixture) set(target string, role TerminalBrowserRole) error {
	_, err := f.service.SetTerminalParticipantRole(f.ctx, f.account, f.id, target, role, true)
	return err
}

// Whoever only watches from now on does not type again by joining with a code that lets people type.
func TestALoweredRoleMakesTheJoinCodeWatchOnlyPostgres(t *testing.T) {
	f := newSharedTerminalFixture(t)
	for name, target := range map[string]func(TerminalGuestSession) string{
		"a guest":            func(guest TerminalGuestSession) string { return guest.ID },
		"a member of a team": func(TerminalGuestSession) string { return f.mate },
	} {
		code := f.code(t, TerminalBrowserRoleInteractive)
		lowered, other := f.join(t, code), f.join(t, code)
		if err := f.set(target(lowered), TerminalBrowserRoleViewer); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if again := f.guestRole(t, f.join(t, code)); again != "viewer" {
			t.Errorf("%s joined with the same code as %s", name, again)
		}
		// Nobody else is disconnected: their role and the generation their connection was let in with are the same.
		if role := f.guestRole(t, other); role != "interactive" {
			t.Errorf("%s was lowered, another guest is %s now", name, role)
		}
		if read, err := f.service.TerminalCodeAccess(f.ctx, f.account, f.id); err != nil || read.Generation != code.Generation || read.Role != "viewer" || !read.Enabled {
			t.Errorf("%s was lowered, the code is %+v %v", name, read, err)
		}
	}
}

func TestRemoveKeepsAPersonOutPostgres(t *testing.T) {
	f := newSharedTerminalFixture(t)
	out := [2]string{"none", "none"}
	interactive := func() {
		f.exec(`UPDATE terminal_browser_access_policies SET interactive_emails=allowed_emails WHERE terminal_session_id=$1`, f.id)
	}
	interactive()
	code := f.code(t, TerminalBrowserRoleViewer)
	first := f.join(t, code)
	f.exec(`UPDATE teams SET display_name='Acme' WHERE team_id=$1`, f.teamOne)
	for name, target := range map[string]string{"team and email": f.both, "email alone": f.outsider} {
		if f.roles(t, target)[1] != "interactive" {
			t.Fatalf("%s: %v before", name, f.roles(t, target))
		}
		if err := f.remove(t, target); err != nil || f.roles(t, target) != out {
			t.Errorf("%s: %v, roles %v after", name, err, f.roles(t, target))
		}
	}
	policy, err := f.service.TerminalBrowserAccessPolicy(f.ctx, f.account, f.id)
	if err != nil || policy.Audience != "owner" || len(policy.AllowedEmails)+len(policy.InteractiveEmails) != 0 {
		t.Errorf("the last address leaves %+v %v", policy, err)
	}
	if role := f.guestRole(t, first); role != "viewer" {
		t.Errorf("a guest who is in, after somebody else was removed: %s", role)
	}
	if err := f.remove(t, f.outsider); !errors.Is(err, ErrTerminalParticipantGone) {
		t.Errorf("somebody no share lets in: %v", err)
	}
	if _, err := f.service.JoinTerminalWithCode(f.ctx, f.id, code.Code, "Back again", ""); !errors.Is(err, ErrTerminalCodeInvalid) {
		t.Errorf("the code still lets people in: %v", err)
	}

	// A share for more people cannot leave one of them out: nothing changes, and it is named.
	for share, set := range map[string]func(){
		"invalid.test": func() { f.share("specific_emails", "", "*@invalid.test", f.mate+"@invalid.test") },
		"Acme":         func() { f.share("team", f.teamOne) },
	} {
		set()
		before := f.roles(t, f.mate)
		var wider *TerminalWiderShareError
		if err := f.remove(t, f.mate); !errors.As(err, &wider) || !strings.Contains(wider.Share, share) || f.roles(t, f.mate) != before || before[0] != "viewer" {
			t.Errorf("shared with everyone in %s: %v, roles %v, before %v", share, err, f.roles(t, f.mate), before)
		}
	}
	f.share("owner", "")
	if err := f.remove(t, f.mate); err != nil || f.roles(t, f.mate) != out {
		t.Errorf("the team's share alone: %v, roles %v", err, f.roles(t, f.mate))
	}

	// A guest: the code lets nobody new in, those who are in stay and can come back until the code's own time is up.
	code = f.code(t, TerminalBrowserRoleViewer)
	removed, stays := f.join(t, code), f.join(t, code)
	if err := f.remove(t, removed.ID); err != nil || f.guestRole(t, removed) != "none" {
		t.Errorf("a removed guest: %v, role %s", err, f.guestRole(t, removed))
	}
	if _, err := f.service.JoinTerminalWithCode(f.ctx, f.id, code.Code, "Back again", ""); !errors.Is(err, ErrTerminalCodeInvalid) {
		t.Errorf("a removed guest joined again: %v", err)
	}
	if _, err := f.service.AuthenticateTerminalGuest(f.ctx, f.id, stays.Token); err != nil || f.guestRole(t, stays) != "viewer" {
		t.Errorf("another guest: %v, role %s", err, f.guestRole(t, stays))
	}
	if read, err := f.service.TerminalCodeAccess(f.ctx, f.account, f.id); err != nil || read.Enabled || !slices.ContainsFunc(read.Guests, func(g TerminalCodeGuest) bool { return g.ID == stays.ID }) {
		t.Errorf("the owner sees the code as %+v %v", read, err)
	}
	if err := f.set(stays.ID, TerminalBrowserRoleInteractive); err != nil || f.guestRole(t, stays) != "interactive" {
		t.Errorf("the role of a guest who stayed: %v, %s", err, f.guestRole(t, stays))
	}
	f.join(t, f.code(t, TerminalBrowserRoleViewer)) // the owner can make a new one
}

// A role change starts with the team's share, and says what holds when the browser share does not follow.
func TestARoleChangeThatFailsSaysWhatHoldsPostgres(t *testing.T) {
	f := newSharedTerminalFixture(t)
	function := "rm_refuse_" + f.suffix
	f.exec(`CREATE FUNCTION ` + function + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DROP FUNCTION `+function+`() CASCADE`)
	})
	refusing := func(table string, change func()) {
		f.exec(`CREATE TRIGGER ` + function + ` BEFORE INSERT OR UPDATE ON ` + table + ` FOR EACH ROW WHEN (NEW.terminal_session_id='` + f.id + `') EXECUTE FUNCTION ` + function + `()`)
		change()
		f.exec(`DROP TRIGGER ` + function + ` ON ` + table)
	}
	for _, role := range []TerminalBrowserRole{TerminalBrowserRoleInteractive, TerminalBrowserRoleViewer} {
		before := f.roles(t, f.both)
		refusing("team_terminal_session_grants", func() {
			if err := f.set(f.both, role); err == nil || f.roles(t, f.both) != before {
				t.Errorf("to %s without the team's share: %v, roles %v, before %v", role, err, f.roles(t, f.both), before)
			}
		})
		says := "They can type through the team share now"
		if role == TerminalBrowserRoleViewer {
			says = "They can only watch through the team share now"
		}
		refusing("terminal_browser_access_policies", func() {
			var half *TerminalAccessHalfChangedError
			if err := f.set(f.both, role); !errors.As(err, &half) || !strings.HasPrefix(half.Now, says) || f.roles(t, f.both) != [2]string{string(role), before[1]} {
				t.Errorf("to %s without the browser share: %v, told %+v, roles %v, before %v", role, err, half, f.roles(t, f.both), before)
			}
		})
		if err := f.set(f.both, role); err != nil || f.roles(t, f.both) != [2]string{string(role), string(role)} {
			t.Errorf("to %s once more: %v, roles %v", role, err, f.roles(t, f.both))
		}
	}

	// Somebody else changes the browser share meanwhile: it is read and changed once more.
	tries := 0
	err := f.service.editTerminalBrowserPolicy(f.ctx, f.account, f.id, func(policy *TerminalBrowserAccessPolicy) bool {
		if tries++; tries == 1 {
			f.exec(`UPDATE terminal_browser_access_policies SET generation=generation+1 WHERE terminal_session_id=$1`, f.id)
		}
		policy.InteractiveEmails = []string{f.outsider + "@invalid.test"}
		return true
	})
	if err != nil || tries != 2 || f.roles(t, f.outsider)[1] != "interactive" {
		t.Errorf("after a conflict: %v, %d tries, roles %v", err, tries, f.roles(t, f.outsider))
	}
	if _, err := teams.NewService(f.store).ResolveTerminalSession(f.ctx, f.mate, f.id); err != nil {
		t.Errorf("the rest of the team: %v", err)
	}
}
