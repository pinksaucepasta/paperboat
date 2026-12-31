package tunneldispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
)

// A person's console reaches only their own online machine, in a workspace that machine may publish in.
func TestOnlyThePersonsOwnOnlineMachineIsAskedForATunnelOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run PostgreSQL integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, other, team, machine := "usr_tc_owner_"+suffix, "usr_tc_other_"+suffix, "team_tc_"+suffix, "mch_tc_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, other} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, user, "workos_"+user, user+"@example.test")
		defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, user)
	}
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online)
 VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true)`, machine, owner, "env_"+machine)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)

	dispatcher := &Dispatcher{db: store}
	ask := func(actor, teamID string) error {
		environment, err := dispatcher.environment(ctx, Request{ActorID: actor, MachineID: machine, TeamID: teamID})
		if err == nil && environment != "env_"+machine {
			t.Fatalf("environment = %q", environment)
		}
		return err
	}
	if err := ask(owner, ""); err != nil {
		t.Fatalf("own online machine: %v", err)
	}
	if err := ask(other, ""); !errors.Is(err, ErrMachineOffline) {
		t.Errorf("another account's machine: %v", err)
	}
	if err := ask(other, team); !errors.Is(err, ErrMachineOffline) {
		t.Errorf("another account's machine through a team: %v", err)
	}
	for name, change := range map[string][2]string{
		"offline":             {`online=false`, `online=true`},
		"without a seat":      {`seat_state='released'`, `seat_state='occupied'`},
		"disconnected":        {`disconnected_at=now()`, `disconnected_at=NULL`},
		"moved into the team": {`owner_team_id='` + team + `'`, `owner_team_id=NULL`},
	} {
		exec(`UPDATE paperboat.user_machines SET `+change[0]+` WHERE id=$1`, machine)
		if err := ask(owner, ""); !errors.Is(err, ErrMachineOffline) {
			t.Errorf("%s: %v", name, err)
		}
		exec(`UPDATE paperboat.user_machines SET `+change[1]+` WHERE id=$1`, machine)
	}
	if err := ask(owner, ""); err != nil {
		t.Fatalf("back as it was: %v", err)
	}
	// A team's machine is asked by whoever may create tunnels there, whoever added it.
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, other)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, team)
	defer store.SQL().ExecContext(ctx, `DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2,configured_capabilities=ARRAY['tunnel_host'] WHERE id=$1`, machine, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, machine, owner)
	teamstest.SetMachineAccess(t, store, team, machine, other, "tunnel_manage")
	if err := ask(other, team); err != nil {
		t.Errorf("a member with the grant, on the team's machine: %v", err)
	}
	if err := ask(owner, team); !errors.Is(err, ErrMachineOffline) {
		t.Errorf("who added the team's machine, without the grant: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL,configured_capabilities='{}' WHERE id=$1`, machine)

	// Config sync asks for the terminal right instead, and only of the person's own machine.
	plan := func(actor string) error {
		_, err := dispatcher.terminalEnvironment(ctx, Request{ActorID: actor, MachineID: machine})
		return err
	}
	if err := plan(owner); err != nil {
		t.Errorf("own machine's config sync: %v", err)
	}
	if err := plan(other); !errors.Is(err, ErrTerminalDenied) {
		t.Errorf("another account's config sync: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET online=false WHERE id=$1`, machine)
	if err := plan(owner); !errors.Is(err, ErrMachineOffline) {
		t.Errorf("config sync of an offline machine: %v", err)
	}
}
