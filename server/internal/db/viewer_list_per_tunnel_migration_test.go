package db

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pressly/goose/v3"
)

// Migrations 1008 to 1011 leave each tunnel one list of people, the one saved last, and every web route of it follows it;
// the list goes with its tunnel, not with a route.
func TestOneViewerListPerTunnelMigrationOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_MIGRATION_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("empty isolated migration PostgreSQL DSN required")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var exists bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.users') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("requires empty isolated database: exists=%v error=%v", exists, err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what, want, q string) {
		t.Helper()
		var got string
		if err := store.SQL().QueryRowContext(ctx, q).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %q, %v; want %q", what, got, err, want)
		}
	}
	exec(`CREATE SCHEMA paperboat`)
	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err = goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 1007); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('usr_one','usr_one','one@test.invalid','active')`)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES('mch_one','usr_one','env_one','linux','amd64','/workspace','online','occupied')`)
	for _, tunnel := range []string{"1", "2"} {
		endpoint := "00000000-0000-4000-8000-00000000000" + tunnel
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,summary_code,created_at,updated_at) VALUES('tun_'||$1::text,'usr_one','one'||$1::text,'active','private',1,'endpoint_'||$2::text,'https://'||$2::text||'.tunnels.example.test','mch_one','usr_one','pending',now(),now())`, tunnel, endpoint)
		for _, route := range []string{"a", "b"} {
			exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id) VALUES('rte_'||$1::text||$2::text,'tun_'||$1::text,$2::text,'http','managed',$3::text||'.tunnels.example.test','/'||$2::text,'http','127.0.0.1:3400','active',1,'usr_one','usr_one')`, tunnel, route, endpoint)
		}
	}
	for _, row := range []struct{ tunnel, route, email, at string }{
		{"tun_1", "rte_1a", "new@example.test", "2026-12-02"},
		{"tun_1", "rte_1b", "old@example.test", "2026-12-01"},
		{"tun_2", "rte_2a", "two@example.test", "2026-12-01"},
	} {
		exec(`INSERT INTO paperboat.browser_viewer_policies(resource_kind,resource_id,route_id,owner_account_id,audience,allowed_emails,generation,updated_by_account,updated_at) VALUES('tunnel',$1,$2,'usr_one','specific_emails',ARRAY[$3::text],3,'usr_one',$4::timestamptz)`, row.tunnel, row.route, row.email, row.at)
	}
	if err = goose.UpContext(ctx, store.SQL(), migrationsDir); err != nil {
		t.Fatal(err)
	}
	const lists = `SELECT coalesce(string_agg(resource_id||' '||allowed_emails[1]||' '||generation, ', ' ORDER BY resource_id),'') FROM paperboat.browser_viewer_policies`
	want("the lists", "tun_1 new@example.test 3, tun_2 two@example.test 3", lists)
	want("what the routes follow", "rte_1a private 3, rte_1b private 3, rte_2a private 3, rte_2b private 3", `SELECT string_agg(route_id||' '||effective_access_mode||' '||viewer_policy_generation, ', ' ORDER BY route_id) FROM paperboat.current_tunnel_route_viewer_policy`)
	exec(`DELETE FROM paperboat.tunnel_routes WHERE id='rte_1a'`)
	want("the lists after a route is deleted", "tun_1 new@example.test 3, tun_2 two@example.test 3", lists)
	exec(`DELETE FROM paperboat.tunnels WHERE id='tun_1'`)
	want("the lists after a tunnel is deleted", "tun_2 two@example.test 3", lists)
}
