package db

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// A team member's list of temporary tunnels and its total on a team machine shared with 20,000 of them: every row needs the
// host's policy check, which ran per row (about 2.5 ms each, 33 s for a total). Each host check runs once per host
// now (migration 174), so the total and a page take well under a few seconds.
func TestTotalOverTwentyThousandTemporaryTunnelsOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() }) // after the fixture cleanup below
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	owner, member, team, host := "pt_owner_"+s, "pt_member_"+s, "pt-team-"+s, "pt_host_"+s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, owner, member)
	// Later tests on the same database (reconciliation scans every active lease) must not see these.
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, step := range []struct {
			query string
			args  []any
		}{
			{`DELETE FROM paperboat.tunnels WHERE created_by_host_id=$1`, []any{host}},
			{`DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, []any{host}},
			{`DELETE FROM paperboat.workspace_policies WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.team_members WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.user_machines WHERE id=$1`, []any{host}},
			{`DELETE FROM paperboat.teams WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.users WHERE id IN ($1,$2)`, []any{owner, member}},
		} {
			if _, err := store.SQL().ExecContext(cleanup, step.query, step.args...); err != nil {
				t.Errorf("cleanup: %v\n%s", err, step.query)
			}
		}
	})
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end)
VALUES($1,$2,'active','team',5,now()-interval '1 hour',now()+interval '1 hour')`, "bw_"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,
configured_capabilities,observed_capabilities) VALUES($1,$2,$1,'pt-host','linux','amd64','/w','online','occupied',true,ARRAY['tunnel_host'],ARRAY['tunnel_host'])`, host, owner)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, team, host, owner)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:test')`, team)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT id,0,false,'role','member','machine',$2,'tunnel_manage',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, team, host)
	// The insert triggers (hostname reservation, topic publish with its audience query, NOTIFY) cost about 6 ms per row,
	// so 5,000 rows hit the 30 s statement_timeout on a loaded host; they are not what this test measures. The
	// transaction restores them on commit and on rollback.
	tx, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	step := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	step(`ALTER TABLE paperboat.tunnels DISABLE TRIGGER USER`)
	step(`ALTER TABLE paperboat.tunnel_routes DISABLE TRIGGER USER`)
	step(`ALTER TABLE paperboat.tunnel_leases DISABLE TRIGGER USER`)
	for from := 0; from < 20000; from += 5000 {
		step(`INSERT INTO paperboat.tunnel_leases(tunnel_id,owner_machine_id,owner_session_id,owner_session_kind,lease_deadline)
SELECT 'pt_leased_'||g||'_'||$1::text,$2,'session','local_lease',now()+interval '1 hour' FROM generate_series($3::int,$3::int+4999) g`, s, host, from)
		step(`INSERT INTO paperboat.tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
SELECT 'pt_leased_'||g||'_'||$1::text,$2,'pt-'||g,'team','endpoint_'||gen_random_uuid(),'https://pt'||g||'-'||$1::text||'.example.test',$3,$2 FROM generate_series($4::int,$4::int+4999) g`, s, owner, host, from)
		step(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,created_by_actor_id,updated_by_actor_id)
SELECT 'rte_pt_leased_'||g||'_'||$1::text||'_default','pt_leased_'||g||'_'||$1::text,'default','http','managed','pt'||g||'-'||$1::text||'.example.test','http','127.0.0.1:3000',$2,$2 FROM generate_series($3::int,$3::int+4999) g`, s, owner, from)
	}
	step(`SET CONSTRAINTS ALL IMMEDIATE`)
	step(`ALTER TABLE paperboat.tunnel_leases ENABLE TRIGGER USER`)
	step(`ALTER TABLE paperboat.tunnel_routes ENABLE TRIGGER USER`)
	step(`ALTER TABLE paperboat.tunnels ENABLE TRIGGER USER`)
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec(`ANALYZE paperboat.tunnels`)
	exec(`ANALYZE paperboat.tunnel_leases`)
	exec(`ANALYZE paperboat.tunnel_routes`)

	started := time.Now()
	total, err := store.Queries().CountTunnelsV1(ctx, dbsqlc.CountTunnelsV1Params{AccountID: member, Lifetime: "temporary"})
	if err != nil || total != 20000 {
		t.Fatalf("total %d, %v; want the 20,000 tunnels the member may manage", total, err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("counting 20,000 manageable tunnels took %v", took)
	}
	started = time.Now()
	page, err := store.Queries().ListTunnelsV1(ctx, dbsqlc.ListTunnelsV1Params{AccountID: member, Lifetime: "temporary", RowLimit: 51})
	if err != nil || len(page) != 51 {
		t.Fatalf("first page: %d rows, %v", len(page), err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the first page of 20,000 manageable tunnels took %v", took)
	}
	t.Logf("20,000 tunnels: total and first page in %v", time.Since(started))
}
