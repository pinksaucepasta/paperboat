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
