package audit

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// eventAbout is an event written as one literal: its type and the kind of thing it is about.
var eventAbout = regexp.MustCompile(`EventType:\s*"([a-z_]+\.[a-z_]+)"[^{}]*?ResourceType:\s*"([a-z0-9_]+)"`)

// No customer's kind of event may be written where no log shows it: the source writes only kinds of target that have a
// workspace (the writer refuses the rest under test, reach.go), and the database files each of those kinds.
func TestEveryCustomerEventReachesALog(t *testing.T) {
	err := filepath.WalkDir("../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range eventAbout.FindAllStringSubmatch(string(raw), -1) {
			if m[2] == "route" || m[2] == "domain_binding" { // tunnelv1's own input: stored as events about the tunnel
				continue
			}
			actor := ActorUser
			if m[2] == "audit_log" { // only staff write about the whole log
				actor = ActorAdmin
			}
			if err := reachesALog(m[1], m[2], actor); err != nil {
				t.Errorf("%s: %v", path, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	store := openTestDB(t)
	tx, err := store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Everything here is rolled back, so the rows need only what the filing reads.
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{"users", "teams", "user_machines", "user_machine_terminal_sessions", "tunnels", "tunnel_routes",
		"operations", "workspace_domains", "cli_client_sessions", "recipes", "api_tokens", "machine_ssh_host_key_sets",
		"user_machine_maintenance_approvals", "user_machine_pairings", "control_helpers", "control_environments",
		"control_config_repositories", "environment_named_vaults"} {
		loosen(t, tx, table)
	}
	for _, row := range []string{
		`users(id) VALUES('usr_own')`, `users(id) VALUES('usr_member')`,
		`teams(team_id,display_name) VALUES('team_a','A')`,
		`user_machines(id,user_id,alias,environment_id) VALUES('um_own','usr_own','laptop','env_own')`,
		`user_machines(id,user_id,alias,owner_team_id,environment_id) VALUES('um_team','usr_own','server','team_a','env_team')`,
		`user_machine_terminal_sessions(id,user_machine_id,owner_account,name) VALUES('ts_1','um_own','usr_own','work')`,
		`tunnels(id,account_id,name) VALUES('tnl_1','usr_own','web')`,
		`tunnel_routes(id,tunnel_id) VALUES('rt_1','tnl_1')`,
		`operations(id,account_id,resource_kind,resource_id,idempotency_key) VALUES('op_1','usr_own','route','rt_1','k')`,
		`workspace_domains(id,account_id,hostname) VALUES('dom_1','usr_own','a.example.test')`,
		`recipes(id,account_id,team_id,name) VALUES('recipe_1','usr_own','team_a','ci')`,
		`api_tokens(id,account_id,team_id,name) VALUES('apitok_1','usr_own','team_a','deploy')`,
		`cli_client_sessions(id,user_id) VALUES('cli_own','usr_own')`,
		`cli_client_sessions(id,user_id,recipe_id) VALUES('cli_recipe','usr_own','recipe_1')`,
		`machine_ssh_host_key_sets(id,user_machine_id) VALUES('keys_1','um_team')`,
		`user_machine_maintenance_approvals(id,user_machine_id,user_id) VALUES('appr_1','um_team','usr_own')`,
		`user_machine_pairings(id,bootstrap_owner_account) VALUES('pair_own','usr_own')`,
		`user_machine_pairings(id,bootstrap_owner_account,workspace_team_id) VALUES('pair_team','usr_own','team_a')`,
		`environment_named_vaults(id,owner_account,name) VALUES('vault_own','usr_own','prod')`,
		`control_environments(id,owner_user_id) VALUES('env_free','usr_own')`,
		`control_helpers(id,environment_id) VALUES('helper_1','env_free')`,
		`control_config_repositories(id,owner_user_id) VALUES('repo_1','usr_own')`,
	} {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO paperboat.`+row); err != nil {
			t.Fatalf("%s: %v", row, err)
		}
	}
	const own, team = "personal:usr_own", "team:team_a"
	cases := []struct{ resource, id, metadata, want string }{
		{"account", "usr_own", `{}`, own},
		{"account_e2ee_root", "root", `{}`, own},
		{"api_token", "apitok_1", `{}`, team},
		{"billing_workspace", "team:team_a", `{}`, team},
		{"billing_workspace", "personal:usr_own", `{}`, own},
		{"billing_workspace_operation", "op", `{"workspace_id":"team:team_a"}`, team},
		{"client_session", "cli_own", `{}`, own},
		{"client_session", "cli_recipe", `{}`, team},
		{"client_session", "cli_own", `{"api_token_id":"apitok_1"}`, team},
		{"config_environment", "env_team", `{}`, team},
		{"config_repository", "repo_1", `{}`, own},
		{"device_grant", "grant", `{}`, own},
		{"diagnostic_upload", "upload", `{}`, own},
		{"environment", "env_own", `{}`, own},
		{"environment_vault", "vault_own", `{}`, own},
		{"helper", "helper_1", `{}`, own},
		{"machine", "um_team", `{}`, team},
		{"machine_access", "um_own", `{"capability":"terminal"}`, own},
		{"machine_service", "svc", `{"workspace":"team:team_a","machine_id":"um_team"}`, team},
		{"machine_ssh_host_key_set", "keys_1", `{}`, team},
		{"machine_ssh_target", "um_team", `{}`, team},
		{"operation", "op_1", `{}`, own},
		{"pairing", "pair_own", `{}`, own},
		{"pairing", "pair_team", `{}`, team},
		{"peer_endpoint_certificate", "cert", `{"endpoint_id":"um_team"}`, team},
		{"peer_endpoint_enrollment", "enrollment", `{"endpoint_id":"cli_own"}`, own},
		{"peer_network_identity", "um_own", `{"endpoint_id":"um_own"}`, own},
		{"personal_bucket", "usr_own", `{}`, own},
		{"personal_inbox", "usr_own", `{}`, own},
		{"personal_recording", "usr_own", `{}`, own},
		{"private_access", "", `{}`, own},
		{"recipe", "recipe_1", `{}`, team},
		{"selfhost_installation", "srv", `{"scope_kind":"team","scope_id":"team_a"}`, team},
		{"support_reference", "ref", `{}`, own},
		{"team", "team_a", `{}`, team},
		{"terminal_session", "ts_1", `{}`, own},
		{"tunnel", "tnl_1", `{}`, own},
		{"user", "usr_own", `{}`, own},
		{"user_machine", "um_own", `{}`, own},
		{"user_machine_maintenance_approval", "appr_1", `{}`, team},
		{"workspace_domain", "dom_1", `{}`, own},
		{"workspace_policy", "usr_own", `{}`, own},
	}
	filed := map[string]bool{}
	for i, c := range cases {
		filed[c.resource] = true
		var got sql.NullString
		if err := tx.QueryRowContext(t.Context(), `INSERT INTO paperboat.audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata)
 VALUES('reach_'||$1::int,'usr_own','user','user.signed_in',$2,$3,$4::jsonb) RETURNING activity_workspace_id`, i, c.resource, c.id, c.metadata).Scan(&got); err != nil {
			t.Fatalf("%s: %v", c.resource, err)
		}
		if got.String != c.want {
			t.Errorf("an event about %s %s %s is in %q, want %q", c.resource, c.id, c.metadata, got.String, c.want)
		}
	}
	for _, resource := range ResourceTypes {
		if !filed[resource] {
			t.Errorf("no case files an event about a %s", resource)
		}
	}
	for resource := range filed {
		if !slices.Contains(ResourceTypes, resource) {
			t.Errorf("%s is filed and not in ResourceTypes", resource)
		}
	}
}

// loosen takes away, inside tx, what would make a row of table need more than the columns a test names.
func loosen(t *testing.T, tx *sql.Tx, table string) {
	t.Helper()
	if _, err := tx.ExecContext(t.Context(), `DO $$
DECLARE r record; tbl regclass := 'paperboat.`+table+`';
BEGIN
 EXECUTE format('ALTER TABLE %s DISABLE TRIGGER USER', tbl);
 FOR r IN SELECT conname FROM pg_constraint WHERE conrelid=tbl AND contype IN ('f','c') LOOP
  EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I', tbl, r.conname);
 END LOOP;
 FOR r IN SELECT a.attname FROM pg_attribute a WHERE a.attrelid=tbl AND a.attnum>0 AND NOT a.attisdropped AND a.attnotnull AND a.attidentity=''
  AND NOT EXISTS(SELECT 1 FROM pg_index i WHERE i.indrelid=tbl AND i.indisprimary AND a.attnum=ANY(i.indkey)) LOOP
  EXECUTE format('ALTER TABLE %s ALTER COLUMN %I DROP NOT NULL', tbl, r.attname);
 END LOOP;
END $$`); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
}
