package usermachines

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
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
		if got, err := service.SSODue(ctx, actor, machine, "", ""); err != nil || got != want {
			t.Errorf("%s: sign-in due=%v, %v, want %v", when, got, err, want)
		}
	}
	manages("never signed in", admin, id("kept"), false)
	due("never signed in", admin, id("kept"), true)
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
