package usermachines

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A team that requires SSO lets an admin manage its machines only with a valid sign-in. Taking a machine out stays open,
// and an update that was approved goes through after the approver's sign-in ran out.
func TestManagingATeamsMachineAsksForItsSSOPostgres(t *testing.T) {
	store := testStore(t)
	ctx, suffix := t.Context(), fmt.Sprint(time.Now().UnixNano())
	owner, admin, exempt, outsider, team := "usr_sso_owner_"+suffix, "usr_sso_admin_"+suffix, "usr_sso_exempt_"+suffix, "usr_sso_out_"+suffix, "sso-team-"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, admin, exempt, outsider} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active,sso_exempt) VALUES($1,$2,1,'admin',true,false),($1,$3,1,'admin',true,false),($1,$4,1,'admin',true,true)`, team, owner, admin, exempt)
	id := func(name string) string { return "mch_sso_" + name + "_" + suffix }
	for _, name := range []string{"kept", "removed", "disconnected"} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$3,$4,'linux','amd64','/workspace','online','occupied',true,1,$5)`,
			id(name), owner, "env_"+id(name), name, team)
	}
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'own','linux','amd64','/workspace','online','occupied',true,1)`, id("own"), admin, "env_"+id("own"))
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	signedIn := func(ago string) {
		exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, admin, ago)
	}
	manages := func(when, actor, machine string, want bool) {
		t.Helper()
		_, renames := service.Rename(ctx, actor, machine, "renamed")
		_, asks := service.RequestMaintenanceApproval(ctx, actor, machine, "update-"+when+actor, "update", "2026.09.08.1", "test", time.Minute)
		_, sleeps := service.SetAvailabilityPolicy(ctx, actor, machine, "sleep-"+when+actor, "allow_sleep", 0)
		for what, err := range map[string]error{"rename": renames, "maintenance": asks, "availability": sleeps} {
			// Only who may is asked here: another refusal means the machine was found.
			if errors.Is(err, ErrNotFound) == want {
				t.Errorf("%s, %s: %v, allowed should be %v", when, what, err, want)
			}
		}
		machines, _, err := service.List(ctx, actor, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		listed := false
		for _, m := range machines {
			listed = listed || m.ID == machine
		}
		if listed != want {
			t.Errorf("%s: listed=%v, want %v", when, listed, want)
		}
	}
	due := func(when, actor, machine string, want bool) {
		t.Helper()
		if got, err := service.SSODue(ctx, actor, SSOSubject{Machine: machine}); err != nil || got != map[bool]string{true: team}[want] {
			t.Errorf("%s: sign-in due=%q, %v, want %v", when, got, err, want)
		}
	}
	manages("never signed in", admin, id("kept"), false)
	due("never signed in", admin, id("kept"), true)
	for account, want := range map[string]bool{admin: true, exempt: false, outsider: false} { // publishing for the team from one's own machine
		if got, err := service.SSODue(ctx, account, SSOSubject{Machine: id("own"), Team: team}); err != nil || got != map[bool]string{true: team}[want] {
			t.Errorf("publishing for the team as %s: due=%q, %v, want %v", account, got, err, want)
		}
	}
	due("own machine", admin, id("own"), false)
	due("outsider", outsider, id("kept"), false)
	due("team's owner", owner, id("kept"), false)
	manages("team's owner", owner, id("kept"), true)
	manages("exempt", exempt, id("kept"), true)
	manages("own machine", admin, id("own"), true)
	signedIn("1 minute")
	manages("signed in", admin, id("kept"), true)
	due("signed in", admin, id("kept"), false)
	approval, err := service.RequestMaintenanceApproval(ctx, admin, id("kept"), "goes-through", "update", "2026.09.08.1", "test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.DecideMaintenanceApproval(ctx, admin, id("kept"), approval.ID, "approved"); err != nil {
		t.Fatal(err)
	}
	signedIn("2 hours")
	manages("ran out", admin, id("kept"), false)
	due("ran out", admin, id("kept"), true)
	// Shared by its owner with two teams of the admin's: as long as one of them stands, a refusal has another cause.
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'shared','linux','amd64','/workspace','offline','occupied',false,1)`, id("shared"), owner, "env_"+id("shared"))
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, id("shared"), owner)
	due("shared with the team", admin, id("shared"), true)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, "two-"+team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, "two-"+team, owner, admin)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, "two-"+team, id("shared"), owner)
	due("shared with a second team nobody pays for", admin, id("shared"), true)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1::text,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, "two-"+team)
	due("shared with a second team", admin, id("shared"), false)
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, "two-"+team)
	due("shared with a second team that is suspended", admin, id("shared"), true)
	// A terminal opened for the team, asked for again without naming the team: by its key, by its id and for a new name.
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,owner_team_id,name,desired_state,runtime_state,idempotency_key) VALUES('terminal_offline_sso'||$4,$1,$2,$3,'for-team','open','running','again')`, id("own"), admin, team, suffix)
	_, again := service.CreateTerminalSession(ctx, admin, id("own"), "for-team", "again")
	_, adopted := service.AdoptOfflineTerminalSession(ctx, admin, id("own"), "terminal_offline_sso"+suffix)
	_, renamed := service.RenameTerminalSession(ctx, admin, id("own"), "terminal_offline_sso"+suffix, "other")
	for what, err := range map[string]error{"create again": again, "adopt again": adopted, "rename": renamed} {
		if !errors.Is(err, teams.ErrSSORequired) {
			t.Errorf("%s a team's terminal without the sign-in: %v", what, err)
		}
	}

	consume := func() error {
		_, err := store.Queries().ConsumeUserMachineMaintenanceApproval(ctx, dbsqlc.ConsumeUserMachineMaintenanceApprovalParams{ID: approval.ID, UserMachineID: id("kept")})
		return err
	}
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, owner)
	if consume() == nil {
		t.Error("a suspended team's approved update went through")
	}
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team)
	if err := consume(); err != nil {
		t.Errorf("an approved update after the sign-in ran out: %v", err)
	}
	if err := service.Delete(ctx, admin, id("removed")); err != nil {
		t.Errorf("remove without the sign-in: %v", err)
	}
	if err := service.Disconnect(ctx, admin, id("disconnected")); err != nil {
		t.Errorf("disconnect without the sign-in: %v", err)
	}
}

// Setting up or pairing a team's machine again names the sign-in that is due, not another account's identity; somebody
// the team no longer lets manage it hears what they heard before.
func TestSettingUpATeamsMachineAgainAsksForItsSSOPostgres(t *testing.T) {
	store := testStore(t)
	ctx, suffix := t.Context(), fmt.Sprint(time.Now().UnixNano())
	boss, admin, team := "usr_sso_boss_"+suffix, "usr_sso_again_"+suffix, "sso-again-"+suffix
	deviceTypeFixture(t, store, boss, suffix)
	deviceTypeFixture(t, store, admin, suffix)
	service := deviceTypeService(t, store)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	key := newIntegrationPublicIdentityKey(t)
	setup := func() error {
		_, err := service.Setup(ctx, admin, SetupInput{Alias: "again", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
		return err
	}
	attempt := 0
	pair := func(token bool) error {
		t.Helper()
		attempt++
		name := fmt.Sprintf("sso-again-%d-%s", attempt, suffix)
		input := PairingInput{Alias: "again", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`), Verifier: "verifier-of-at-least-32-characters-" + name}
		if token {
			start, err := service.StartEnrollment(ctx, admin, name)
			if err != nil {
				t.Fatal(err)
			}
			input.EnrollmentToken = start.BootstrapToken
			_, err = service.CreatePairing(ctx, input)
			return err
		}
		pairing, err := service.CreatePairing(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = service.Approve(ctx, admin, pairing.UserCode)
		return err
	}
	if err := setup(); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,sso_required,sso_session_seconds) VALUES($1,$2,1,true,3600)`, team, boss)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true)`, team, boss, admin)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2,state='online',online=true,observed_capabilities=configured_capabilities WHERE public_identity_key=$1`, key, team)
	refused := func(when string, want error) {
		t.Helper()
		for what, err := range map[string]error{"setup": setup(), "install command": pair(true), "approved pairing": pair(false)} {
			if !errors.Is(err, want) {
				t.Errorf("%s, %s: %v, want %v", when, what, err, want)
			}
		}
	}
	refused("sign-in due", teams.ErrSSORequired)
	exec(`UPDATE paperboat.team_members SET role='member',sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, team, admin)
	refused("no admin any more", ErrMachineIdentityConflict)
	exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, team, admin)
	if err := setup(); err != nil {
		t.Errorf("signed in: %v", err)
	}
	// An approval sent again (its answer was lost) gets the first one's answer, and the reason once the sign-in is due.
	pairing, err := service.CreatePairing(ctx, PairingInput{Alias: "again", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`), Verifier: "verifier-of-at-least-32-characters-twice-" + suffix})
	if err != nil {
		t.Fatal(err)
	}
	first, firstErr := service.Approve(ctx, admin, pairing.UserCode)
	if second, err := service.Approve(ctx, admin, pairing.UserCode); second.ID != first.ID || !errors.Is(err, firstErr) {
		t.Errorf("approved twice: %q %v, the first time %q %v", second.ID, err, first.ID, firstErr)
	}
	exec(`UPDATE paperboat.team_members SET sso_verified_at=NULL WHERE team_id=$1 AND account_id=$2`, team, admin)
	if _, err := service.Approve(ctx, admin, pairing.UserCode); !errors.Is(err, teams.ErrSSORequired) {
		t.Errorf("approved again with the sign-in due: %v", err)
	}
}
