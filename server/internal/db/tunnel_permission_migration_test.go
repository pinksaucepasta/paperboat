package db

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pressly/goose/v3"
)

// Migration 841 turns the stored preview permission into the tunnel one: a deny on previews becomes a deny on tunnels, an
// allow on previews alone gives nothing, the stricter default access wins, and nobody may do more on a machine than before.
func TestTunnelPermissionMigrationWidensNothing(t *testing.T) {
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
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA paperboat`)
	goose.SetBaseFS(migrationsFS)
	goose.SetTableName("paperboat.goose_db_version")
	if err = goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 839); err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	owner, member, team := "own"+s, "mem"+s, "t"+s
	for _, u := range []string{owner, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	// denied: previews denied, tunnels allowed. previews: previews allowed alone. both: both allowed. all: "*" allowed.
	for _, m := range []string{"denied", "previews", "both", "all"} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,$4)`, m+s, owner, m, team)
		exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, m+s, owner)
	}
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES('tun'||$1,$2,'kept','active','public',1,'endpoint_'||overlay(overlay(gen_random_uuid()::text PLACING '4' FROM 15) PLACING '8' FROM 20),'https://pb-'||$1||'.example.test','both'||$1,$2)`, s, owner)
	exec(`INSERT INTO paperboat.preview_leases(id,endpoint,account_id,actor_id,owner_machine_id,owner_session_id,owner_session_kind,target_scheme,target_address,access_mode,lease_deadline) VALUES('pv'||$1,'https://pv-'||$1||'.example.test',$2,$2,'both'||$1,'s','foreground','http','127.0.0.1:1','public',now()+interval '1 hour')`, s, owner)
	exec(`INSERT INTO paperboat.preview_handovers(preview_id,tunnel_id,policy_generation) VALUES('pv'||$1,'tun'||$1,1)`, s)

	source := `{
  // who may do what: "preview_manage" // in a comment
  "default_access": {"previews": "team", "tunnels": "public",},
  "rules": [
    {"src": ["*"], "dst": ["machine:#previews` + s + `"], "allow": ["preview_manage"]},
    {"src": ["*"], "dst": ["machine:#denied` + s + `", "machine:#both` + s + `"], "allow": ["preview_manage", "tunnel_manage", "exec"], "note": "see // the wiki, \"previews\""},
    {"src": ["*"], "dst": ["machine:#denied` + s + `"], "deny": ["preview_manage"]}, /* off */
    {"src": ["*"], "dst": ["machine:#all` + s + `"], "allow": ["*"]},
    {"src": ["*"], "dst": ["preview:#gone"], "allow": ["inspect"]},
    {"src": ["user:#` + member + `"], "dst": ["preview:#pv` + s + `"], "deny": ["inspect"]},
  ],
  "tests": [
    {"src": "user:#` + member + `", "dst": "machine:#previews` + s + `", "allow": ["preview_manage"]},
    {"src": "user:#` + member + `", "dst": "machine:#both` + s + `", "allow": ["preview_manage", "exec"]},
  ],
}`
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,4,$2,'x')`, team, source)
	rule := func(n int, deny bool, subjectKind, subject, targetKind, target string, actions ...string) {
		t.Helper()
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT p.id,$2,$3,$4,$5,$6,$7,a,int4range(1,65536) FROM paperboat.workspace_policies p CROSS JOIN unnest($8::text[]) a WHERE p.team_id=$1`, team, n, deny, subjectKind, subject, targetKind, target, actions)
	}
	rule(0, false, "all", "", "machine", "previews"+s, "preview_manage")
	rule(1, false, "all", "", "machine", "denied"+s, "preview_manage", "tunnel_manage", "exec")
	rule(1, false, "all", "", "machine", "both"+s, "preview_manage", "tunnel_manage", "exec")
	rule(2, true, "all", "", "machine", "denied"+s, "preview_manage")
	rule(3, false, "all", "", "machine", "all"+s, policy.MachineActions...)
	rule(3, false, "all", "", "machine", "all"+s, "preview_manage")
	rule(5, true, "account", member, "preview", "pv"+s, "inspect")
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES
 ('only'||$1,$2,$3,'only',sha256('a'),'[{"dst":["machine:*"],"allow":["preview_manage"]}]',now()+interval '1 day'),
 ('some'||$1,$2,$3,'some',sha256('b'),('[{"dst":["preview:gone","preview:pv'||$1||'"],"allow":["inspect"]},{"dst":["machine:*"],"allow":["preview_manage","exec"]}]')::jsonb,now()+interval '1 day')`, s, owner, team)
	exec(`INSERT INTO paperboat.api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports) SELECT t||$1,0,'all_machines','',a,int4range(1,65536)
FROM (VALUES('only','preview_manage'),('some','preview_manage'),('some','exec')) v(t,a)`, s)
	exec(`CREATE TABLE before_access AS SELECT a.id AS actor, m.id AS machine, cap, paperboat.machine_capability_allowed(a.id,m.id,cap) AS allowed
FROM paperboat.users a CROSS JOIN paperboat.user_machines m CROSS JOIN unnest(ARRAY['exec','files','preview_manage','tunnel_manage']) cap`)

	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 842); err != nil {
		t.Fatal(err)
	}
	var got string
	var version int
	if err = store.SQL().QueryRowContext(ctx, `SELECT source,version FROM paperboat.workspace_policies WHERE team_id=$1`, team).Scan(&got, &version); err != nil {
		t.Fatal(err)
	}
	want := `{"default_access": {"tunnels": "team"}, "rules": [
 {"src": ["*"], "dst": ["machine:#denied` + s + `", "machine:#both` + s + `"], "allow": ["tunnel_manage", "exec"], "note": "see // the wiki, \"previews\""},
 {"src": ["*"], "dst": ["machine:#denied` + s + `"], "deny": ["tunnel_manage"]},
 {"src": ["*"], "dst": ["machine:#all` + s + `"], "allow": ["*"]},
 {"src": ["user:#` + member + `"], "dst": ["tunnel:#tun` + s + `"], "deny": ["inspect"]}],
 "tests": [{"src": "user:#` + member + `", "dst": "machine:#both` + s + `", "allow": ["exec"]}]}`
	if equal := jsonEqual(t, store, got, want); !equal || version != 5 {
		t.Fatalf("version %d of the policy:\n%s\nwant:\n%s", version, got, want)
	}
	if _, errs := policy.Parse([]byte(got)); len(errs) > 0 {
		t.Fatalf("the server cannot read the converted policy: %v", errs)
	}
	var rows string
	if err = store.SQL().QueryRowContext(ctx, `SELECT coalesce(string_agg(DISTINCT rule||' '||deny||' '||target_id||' '||action, E'\n' ORDER BY rule||' '||deny||' '||target_id||' '||action),'') FROM paperboat.workspace_policy_rules
WHERE action IN ('preview_manage','tunnel_manage','inspect') AND target_kind<>'preview'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	wantRows := []string{"0 false both" + s + " tunnel_manage", "0 false denied" + s + " tunnel_manage", "1 true denied" + s + " preview_manage", "1 true denied" + s + " tunnel_manage",
		"2 false all" + s + " inspect", "2 false all" + s + " tunnel_manage", "3 true tun" + s + " inspect"}
	if !slices.Equal(strings.Split(rows, "\n"), wantRows) {
		t.Fatalf("enforcement rows:\n%s\nwant:\n%s", rows, strings.Join(wantRows, "\n"))
	}
	// Tunnels: only what was allowed for tunnels and for previews before. Everything else as it was.
	var widened, tunnels, others int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE NOT allowed AND now_allowed), count(*) FILTER (WHERE cap='tunnel_manage' AND now_allowed AND actor=$1),
 count(*) FILTER (WHERE cap IN ('exec','files') AND now_allowed<>allowed)
FROM (SELECT *, paperboat.machine_capability_allowed(actor,machine,cap) AS now_allowed FROM before_access) x`, member).Scan(&widened, &tunnels, &others); err != nil || widened != 0 || tunnels != 2 || others != 0 {
		t.Fatalf("gained %d, tunnels of the member %d (want 2: both, all), other actions changed %d, %v", widened, tunnels, others, err)
	}
	var off bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT NOT configured_capabilities @> ARRAY['tunnel_host'] FROM paperboat.user_machines WHERE id='denied'||$1`, s).Scan(&off); err != nil || !off {
		t.Fatalf("the machine whose previews were off for everyone still offers tunnels: %v", err)
	}
	var onlyRevoked, someLive bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT (SELECT revoked_at IS NOT NULL FROM paperboat.api_tokens WHERE id='only'||$1),
 (SELECT revoked_at IS NULL AND scope='[{"dst":["tunnel:kept"],"allow":["inspect"]},{"dst":["machine:*"],"allow":["exec"]}]' FROM paperboat.api_tokens WHERE id='some'||$1)`, s).Scan(&onlyRevoked, &someLive); err != nil || !onlyRevoked || !someLive {
		t.Fatalf("token for previews only revoked=%v, the other kept with its other action=%v, %v", onlyRevoked, someLive, err)
	}
}

func jsonEqual(t *testing.T, store *DB, a, b string) (equal bool) {
	t.Helper()
	if err := store.SQL().QueryRow(`SELECT $1::jsonb=$2::jsonb`, a, b).Scan(&equal); err != nil {
		t.Fatal(err)
	}
	return equal
}
