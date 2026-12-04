package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pressly/goose/v3"
)

// Migrations 540-543 move the per-machine service switches (pb machine capabilities) into deny rules of the machine's
// home policy. Every actor × machine × capability answer must be the same after as the old policy check and switch
// together gave before, for the owner, a team member on a shared personal machine and a team-owned machine.
func TestMachineSwitchesPolicyMigrationKeepsAccess(t *testing.T) {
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
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 539); err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	owner, member, plain := "own"+s, "mem"+s, "pln"+s
	for _, u := range []string{owner, member, plain} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u)
	}
	team := "t" + s
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	all := []string{"file_receive", "preview_launch", "terminal_host", "session_host", "ssh_host", "keep_awake"}
	// pe: personal, terminal and previews off. pb: personal, shared with the team, files off. tm: team-owned, SSH off.
	// pl: another owner's personal machine, everything on, whose plain personal policy keeps its own rule.
	machines := []struct {
		id, user, team string
		off            []string
		bound          bool
	}{
		{"pe" + s, owner, "", []string{"terminal_host", "session_host", "preview_launch"}, false},
		{"pb" + s, owner, "", []string{"file_receive"}, true},
		{"tm" + s, owner, team, []string{"ssh_host"}, true},
		{"pl" + s, plain, "", nil, false},
	}
	for _, m := range machines {
		caps := []string{}
		for _, c := range all {
			if !strings.Contains(strings.Join(m.off, ","), c) {
				caps = append(caps, c)
			}
		}
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id,configured_capabilities) VALUES($1,$2,$1,$1,'linux','amd64','/w','online','occupied',true,nullif($3,''),$4)`, m.id, m.user, m.team, caps)
		if m.bound {
			exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, m.id, m.user)
		}
	}
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{"rules":[]}','x')`, team)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT p.id,0,false,'role','member','all_machines','',a,int4range(1,65536) FROM paperboat.workspace_policies p CROSS JOIN unnest(ARRAY['terminal','exec','managed_ssh','files']) a WHERE p.team_id=$1`, team)
	exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,3,'{"rules":[{"src":["*"],"dst":["machine:#pl`+s+`"],"allow":["files"]}]}','x')`, plain)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT id,0,false,'all','','machine','pl'||$2,'files',int4range(1,65536) FROM paperboat.workspace_policies WHERE owner_account=$1`, plain, s)
	// Before: the policy check and the machine's switch together.
	exec(`CREATE TEMP TABLE before_access AS SELECT a.id AS actor, m.id AS machine, cap,
 paperboat.machine_capability_allowed(a.id,m.id,cap) AND m.configured_capabilities @> CASE
  WHEN cap IN ('terminal','exec') THEN ARRAY['terminal_host'] WHEN cap='managed_ssh' THEN ARRAY['ssh_host']
  WHEN cap='files' THEN ARRAY['file_receive'] ELSE ARRAY['preview_launch'] END AS allowed
FROM paperboat.users a CROSS JOIN paperboat.user_machines m CROSS JOIN unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) cap WHERE a.id LIKE '%'||$1`, s)
	if err = goose.UpToContext(ctx, store.SQL(), migrationsDir, 546); err != nil {
		t.Fatal(err)
	}
	var changed []string
	rows, err := store.SQL().QueryContext(ctx, `SELECT actor||' '||machine||' '||cap||' '||allowed FROM before_access WHERE allowed IS DISTINCT FROM paperboat.machine_capability_allowed(actor,machine,cap)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var line string
		if err = rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		changed = append(changed, line)
	}
	rows.Close()
	if len(changed) > 0 {
		t.Fatalf("access changed by the migration (before value shown):\n%s", strings.Join(changed, "\n"))
	}
	var allowed, denied int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE allowed), count(*) FILTER (WHERE NOT allowed AND actor IN ($1,$2)) FROM before_access`, owner, member).Scan(&allowed, &denied); err != nil || allowed < 10 || denied < 5 {
		t.Fatalf("fixture must allow and deny something: %d/%d %v", allowed, denied, err)
	}
	// The switch column now follows the policy: the migrated rules give exactly the switches the machines had.
	var drifted int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines WHERE id LIKE '%'||$1 AND configured_capabilities IS DISTINCT FROM paperboat.machine_switches(id, configured_capabilities)`, s).Scan(&drifted); err != nil || drifted != 0 {
		t.Fatalf("switches differ from the migrated policy: %d %v", drifted, err)
	}
	for _, w := range []struct {
		where, key string
		version    int
		rules      int
	}{{"owner_account", owner, 1, 2}, {"team_id", team, 2, 1}, {"owner_account", plain, 3, 1}} {
		var source string
		var version int
		if err = store.SQL().QueryRowContext(ctx, `SELECT source,version FROM paperboat.workspace_policies WHERE `+w.where+`=$1`, w.key).Scan(&source, &version); err != nil {
			t.Fatal(err)
		}
		d, errs := policy.Parse([]byte(source))
		if len(errs) > 0 || version != w.version || len(d.Rules) != w.rules {
			t.Fatalf("%s v%d %v\n%s", w.key, version, errs, source)
		}
	}
	// The machine gets its on/off set from the same rules.
	var terminalOn, execOn, filesOn, previewOn bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT NOT paperboat.machine_policy_denies('',$1,'terminal'),NOT paperboat.machine_policy_denies('',$1,'exec'),
 NOT paperboat.machine_policy_denies('',$1,'files'),NOT paperboat.machine_policy_denies('',$1,'preview_manage')`, "pe"+s).Scan(&terminalOn, &execOn, &filesOn, &previewOn); err != nil || terminalOn || execOn || !filesOn || previewOn {
		t.Fatalf("machine on/off: terminal=%v exec=%v files=%v preview=%v %v", terminalOn, execOn, filesOn, previewOn, err)
	}
}
