package db

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// publish_machines_audience (migration 817) tells exactly the accounts machines_audience_accounts names, each once, and
// names a team once instead of each member when all of them see the machine.
func TestMachinesAudienceIsToldExactlyOnPostgres(t *testing.T) {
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
	if err := Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	list := func(query string, args ...any) (out []string) {
		t.Helper()
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user := func(name string) string { return "aud_" + name + "_" + s }
	owner, boss, one, two, left, outsider, team := user("owner"), user("boss"), user("one"), user("two"), user("left"), user("outsider"), "aud-team-"+s
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, []string{owner, boss, one, two, left, outsider})
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true),($1,$4,1,'member',true),($1,$5,1,'member',false),($1,$6,1,'admin',true)`, team, owner, one, two, left, boss)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, team)
	machine := func(name string, teamOwned, shared bool, subjectKind, subject string) string {
		t.Helper()
		id := "aud_" + name + "_" + s
		exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, id, owner)
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id)
 VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,1,CASE WHEN $4 THEN $5 END)`, id, owner, name, teamOwned, team)
		if shared {
			exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, team, id, owner)
		}
		if subjectKind != "" {
			exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,(SELECT count(*) FROM paperboat.workspace_policy_rules),false,$2,$3,'machine',$4,'terminal','[1,65536)'::int4range FROM paperboat.workspace_policies WHERE team_id=$1`, team, subjectKind, subject, id)
		}
		return id
	}
	personal := machine("personal", false, false, "", "")
	teams := machine("teams", true, false, "", "")
	teamsOne := machine("teams-one", true, true, "account", one)
	some := machine("some", false, true, "account", one)
	all := machine("all", false, true, "all", "")
	teamsAll := machine("teams-all", true, true, "all", "")
	managers, withOne, everyone, bumps := []string{boss, owner}, []string{boss, one, owner}, []string{boss, one, owner, two}, `SELECT id::text FROM paperboat.account_topic_bumps`
	for _, c := range []struct {
		name     string
		machines []string
		want     []string
		accounts int // rows naming an account
	}{
		{"personal", []string{personal}, []string{owner}, 1},
		{"the team's, no rule", []string{teams}, managers, 2},
		{"the team's, a rule for one member", []string{teamsOne}, withOne, 3},
		{"the team's, a rule for every member", []string{teamsAll}, everyone, 0},
		{"shared with one member", []string{some}, withOne, 3},
		{"shared with every member", []string{all}, everyone, 0},
		{"several", []string{personal, some, teams}, withOne, 3},
		{"none", nil, nil, 0},
	} {
		if got := list(`SELECT unnest(paperboat.machines_audience_accounts($1::text[])) ORDER BY 1`, c.machines); !slices.Equal(got, c.want) {
			t.Fatalf("%s: seen by %v, want %v", c.name, got, c.want)
		}
		exec(`CREATE TEMP TABLE before ON COMMIT DROP AS SELECT account_id,generation FROM paperboat.account_topic_generations WHERE topic='presence'`)
		rows := len(list(bumps))
		exec(`SELECT paperboat.publish_machines_audience($1::text[],'presence')`, c.machines)
		told := list(`SELECT account_id FROM paperboat.account_topic_generations g LEFT JOIN before b USING (account_id)
 WHERE g.topic='presence' AND g.generation=coalesce(b.generation,0)+1 ORDER BY 1`)
		more := list(`SELECT account_id FROM paperboat.account_topic_generations g LEFT JOIN before b USING (account_id)
 WHERE g.topic='presence' AND g.generation>coalesce(b.generation,0)+1`)
		if !slices.Equal(told, c.want) || len(more) != 0 {
			t.Fatalf("%s: told %v (more than once %v), want %v", c.name, told, more, c.want)
		}
		if got := len(list(bumps)) - rows; got != c.accounts {
			t.Fatalf("%s: %d accounts named one by one, want %d", c.name, got, c.accounts)
		}
		exec(`DROP TABLE before`)
	}
	// Many machines of a large team at once: nobody is looked for, the team is told. One of them is told exactly.
	big, bigOwner := "aud-big-"+s, "aud_big_"+s+"_1"
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM (SELECT 'aud_big_'||$1||'_'||g AS u FROM generate_series(1,1100) g) x`, s)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, big, bigOwner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,'aud_big_'||$2||'_'||g,1,'member',true FROM generate_series(1,1100) g`, big, s)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) SELECT id,id,$2 FROM (SELECT 'aud_bm_'||$1||'_'||g AS id FROM generate_series(1,100) g) x`, s, bigOwner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id)
 SELECT 'aud_bm_'||$1||'_'||g,$2,'aud_bm_'||$1||'_'||g,'box'||g,'linux','amd64','/w','online','occupied',true,1,$3 FROM generate_series(1,100) g`, s, bigOwner, big)
	for machines, want := range map[int][2]int{100: {1, 0}, 1: {0, 1}} {
		teamBumps := `SELECT id::text FROM paperboat.team_topic_bumps WHERE team_id=$1 AND topic='presence'`
		teamRows, rows := len(list(teamBumps, big)), len(list(bumps))
		exec(`SELECT paperboat.publish_machines_audience(ARRAY(SELECT 'aud_bm_'||$1||'_'||g FROM generate_series(1,$2::int) g),'presence')`, s, machines)
		if got := [2]int{len(list(teamBumps, big)) - teamRows, len(list(bumps)) - rows}; got != want {
			t.Fatalf("%d machines of a large team: %v team and account rows, want %v", machines, got, want)
		}
	}
	// Who has just lost a service of the team's machine is in no rule any more and still hears of it.
	before := len(list(`SELECT id::text FROM paperboat.team_topic_bumps WHERE team_id=$1`, team))
	exec(`SELECT paperboat.publish_machines_audience(ARRAY[$1],'machine_services')`, teams)
	if got := len(list(`SELECT id::text FROM paperboat.team_topic_bumps WHERE team_id=$1`, team)); got != before+1 {
		t.Fatalf("a change to services told the team %d times, want once", got-before)
	}
}
