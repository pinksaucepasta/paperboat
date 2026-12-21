package db

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// A team machine keeps the user_id of the account that enrolled it. machines_audience_accounts counted that user_id
// for every machine, so a member removed from the team still got account-topic bumps for the machine (and learned
// when the team used it); machine_audience did the same to the enroller's own machines. Here the enroller leaves and the
// machine is renamed: only the remaining member's account topic moves, and none of the enroller's machines.
func TestMachineAudienceDropsRemovedEnrollerOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	owner, enroller, team, machine := "aud_owner_"+s, "aud_enroller_"+s, "aud-team-"+s, "aud_m_"+s
	laptop := "aud_laptop_" + s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	inventory := func(account string) int64 {
		t.Helper()
		var g int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='inventory'`, account).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	machineInventory := func(id string) int64 {
		t.Helper()
		var g int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='inventory'`, id).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@example.test','active' FROM unnest(ARRAY[$1,$2]) x`, owner, enroller)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,x,1,'member',true FROM unnest(ARRAY[$2,$3]) x`, team, owner, enroller)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id,desired_state,desired_version,applied_state,applied_version,created_at,updated_at)
SELECT x||'_env',x||'_env',$2,'active',1,'ready',1,now(),now() FROM unnest(ARRAY[$1,$3]) x`, machine, enroller, laptop)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,owner_team_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation)
VALUES($1,$2,$3,$1||'_env','box','linux','amd64','/w','online','occupied',true,1),($4,$2,NULL,$4||'_env','laptop','linux','amd64','/w','online','occupied',true,1)`,
		machine, enroller, team, laptop)
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, enroller)

	var audience string
	if err := store.SQL().QueryRowContext(ctx, `SELECT array_to_string(paperboat.machine_audience_accounts($1),',')`, machine).Scan(&audience); err != nil || audience != owner {
		t.Fatalf("audience of a team machine after its enroller left: %q %v, want %q", audience, err, owner)
	}
	var peers string
	if err := store.SQL().QueryRowContext(ctx, `SELECT array_to_string(paperboat.machine_audience($1),',')`, machine).Scan(&peers); err != nil || peers != machine {
		t.Fatalf("machine audience of a team machine after its enroller left: %q %v, want only the machine itself", peers, err)
	}
	ownerBefore, enrollerBefore, laptopBefore := inventory(owner), inventory(enroller), machineInventory(laptop)
	exec(`UPDATE paperboat.user_machines SET alias='renamed' WHERE id=$1`, machine)
	exec(`SELECT paperboat.publish_machine_topic(paperboat.machine_audience($1),'inventory')`, machine) // as metering and policy saves do
	if got := machineInventory(laptop); got != laptopBefore {
		t.Fatalf("a team machine's inventory moved its removed enroller's own machine's topic %d -> %d", laptopBefore, got)
	}
	if got := inventory(enroller); got != enrollerBefore {
		t.Fatalf("renaming a team machine moved its removed enroller's inventory topic %d -> %d", enrollerBefore, got)
	}
	if got := inventory(owner); got != ownerBefore+1 {
		t.Fatalf("renaming a team machine moved the member's inventory topic %d -> %d, want +1", ownerBefore, got)
	}
}
