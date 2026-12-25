package usermachines

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
)

// A suspended team's owner and admins manage none of its machines, but still take them out: remove, disconnect, replace.
func TestASuspendedTeamOnlyTakesItsMachinesOutPostgres(t *testing.T) {
	store := testStore(t)
	ctx, suffix := t.Context(), fmt.Sprint(time.Now().UnixNano())
	owner, admin, member, team := "usr_st_owner_"+suffix, "usr_st_admin_"+suffix, "usr_st_member_"+suffix, "st-team-"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, admin, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, team, owner, admin, member)
	id := func(name string) string { return "mch_st_" + name + "_" + suffix }
	for _, name := range []string{"kept", "removed", "disconnected", "old", "new"} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$3,$4,'linux','amd64','/workspace','online','occupied',true,1,$5)`,
			id(name), owner, "env_"+id(name), name, team)
	}
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'own','linux','amd64','/workspace','online','occupied',true,1)`, id("own"), owner, "env_"+id("own"))
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	manages := func(when, actor, machine string, want error) {
		t.Helper()
		_, renames := service.Rename(ctx, actor, machine, "renamed")
		_, asks := service.RequestMaintenanceApproval(ctx, actor, machine, "update-"+when+actor, "update", "2026.09.08.1", "test", time.Minute)
		_, sleeps := service.SetAvailabilityPolicy(ctx, actor, machine, "sleep-"+when+actor, "allow_sleep", 0)
		for what, err := range map[string]error{"rename": renames, "maintenance": asks, "availability": sleeps} {
			// Only who may is asked here: another refusal means the machine was found.
			if errors.Is(err, ErrNotFound) != (want != nil) {
				t.Errorf("%s, %s: %v, want %v", when, what, err, want)
			}
		}
	}
	manages("working", admin, id("kept"), nil)
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, owner)
	manages("suspended", owner, id("kept"), ErrNotFound)
	manages("suspended", admin, id("kept"), ErrNotFound)
	manages("personal", owner, id("own"), nil)

	gone := func(name string) (gone bool) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM paperboat.user_machines WHERE id=$1`, id(name)).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	if err := service.Delete(ctx, member, id("removed")); !errors.Is(err, ErrNotFound) || gone("removed") {
		t.Fatalf("a member removes the team's machine: %v", err)
	}
	if err := service.Delete(ctx, admin, id("removed")); err != nil || !gone("removed") {
		t.Errorf("remove: %v", err)
	}
	if err := service.Disconnect(ctx, owner, id("disconnected")); err != nil || !gone("disconnected") {
		t.Errorf("disconnect: %v", err)
	}
	if err := service.ReplaceMachine(ctx, owner, id("old"), id("new")); err != nil || !gone("old") {
		t.Errorf("replace: %v", err)
	}
	var alias string
	if err := store.SQL().QueryRowContext(ctx, `SELECT alias FROM paperboat.user_machines WHERE id=$1`, id("new")).Scan(&alias); err != nil || alias != "old" {
		t.Errorf("the replacement is called %q, %v", alias, err)
	}
}
