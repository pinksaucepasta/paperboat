package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Migration 812 answers an account without tunnels before it plans the decision; it decides nothing new. 768's function,
// installed beside it, must give the same tunnels for every actor, scope, filter and page, also after access is withdrawn.
func TestTunnelListMatchesThePreviousDecisionsOnPostgres(t *testing.T) {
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
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%.300s", err, query)
		}
	}
	text, err := os.ReadFile("migrations/768_tunnel_list_live_and_stopped.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(text), "FUNCTION paperboat.manageable_tunnel_ids(")
	body, _, ended := strings.Cut(body, "$function$;")
	if !found || !ended {
		t.Fatal("768 does not define manageable_tunnel_ids")
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DROP FUNCTION IF EXISTS paperboat.oracle_tunnel_ids(text,boolean,text,text,text,text,text,timestamptz,text,integer)`)
	})
	exec("CREATE OR REPLACE FUNCTION paperboat.oracle_tunnel_ids(" + body + "$function$;")

	f := newPublicationFixture(t, ctx, store)
	owner, member, outsider := f.users[0], f.users[2], f.users[4]
	sweep := func(stage string) {
		t.Helper()
		var cases, listed int
		var differ *string
		if err := store.SQL().QueryRowContext(ctx, `WITH answers AS (
 SELECT concat_ws(' ',a,ws,team,st,o,m,q,p.id,l) AS ask,
  ARRAY(SELECT x FROM paperboat.manageable_tunnel_ids(a,ws,team,q,st,o,m,p.created_at,p.id,l) x ORDER BY 1) AS now,
  ARRAY(SELECT x FROM paperboat.oracle_tunnel_ids(a,ws,team,q,st,o,m,p.created_at,p.id,l) x ORDER BY 1) AS before
 FROM unnest($1::text[]) a CROSS JOIN (VALUES (false,NULL::text),(true,NULL),(true,$2::text),(true,'pc-other-'||$3::text)) scope(ws,team)
 CROSS JOIN (SELECT ''::text st,''::text o,''::text m,''::text q UNION ALL SELECT s,'','','' FROM unnest(ARRAY['active','paused','deleted','live','expired']) s
  UNION ALL SELECT '',s,'','' FROM unnest($4::text[]) s UNION ALL SELECT '','',s,'' FROM unnest($5::text[]) s
  UNION ALL SELECT '','','',s FROM unnest(ARRAY[$3::text,'no-such-tunnel']) s) filter
 CROSS JOIN (SELECT NULL::timestamptz created_at,NULL::text id UNION ALL (SELECT created_at,id FROM paperboat.tunnels WHERE id LIKE '%'||$3::text ORDER BY id LIMIT 3)) p
 CROSS JOIN unnest(ARRAY[NULL,2]::integer[]) l)
 SELECT count(*),coalesce(sum(cardinality(now)),0),min(ask) FILTER (WHERE now IS DISTINCT FROM before) FROM answers`,
			append(append([]string{}, f.users...), "pc_nobody_"+f.s), f.team, f.s, []string{"mine", "shared", owner, outsider},
			append(append([]string{}, f.machines...), "pc_machine_absent_"+f.s)).Scan(&cases, &listed, &differ); err != nil {
			t.Fatal(err)
		}
		if differ != nil {
			t.Fatalf("%s: another answer for %q", stage, *differ)
		}
		if listed == 0 {
			t.Fatalf("%s: the fixture lists nothing", stage)
		}
		t.Logf("%s: %d lists, %d tunnels in them, none differs", stage, cases, listed)
	}
	sweep("initial")
	exec(`UPDATE paperboat.tunnels SET created_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE id=(SELECT min(id) FROM paperboat.tunnels WHERE id LIKE '%'||$1::text AND desired_state='active')`, f.s)
	sweep("a tunnel past its time limit")
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, f.team, owner)
	sweep("suspended team")
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, member)
	sweep("removed member")
	exec(`UPDATE paperboat.user_machines SET revoked_at=now() WHERE id=$1`, "pc_machine_shared_"+f.s)
	exec(`UPDATE paperboat.user_machines SET deleted_at=now(),state='deleted' WHERE id=$1`, "pc_machine_member_own_"+f.s)
	sweep("revoked and deleted machines")
}
