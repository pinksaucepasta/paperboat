package retention

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Nothing was ever deleted from the tables that grow with traffic. One pass deletes a whole backlog past its
// window in bounded batches, keeps what is inside it, and caps per-account history; every
// policy's statement runs on the migrated schema.
func TestRetentionDrainsBacklogsAndKeepsLiveRowsOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user := "ret_user_" + s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := store.SQL().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		return n
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	// 5,000 idempotency records two days old (past the 24 h window) and 10 fresh ones.
	exec(`INSERT INTO paperboat.managed_ssh_operations(operation_id,user_id,operation_kind,request_hash,resource_id,result_revision,created_at)
SELECT 'retention-op-'||$2||'-'||g,$1,'target_update',sha256(convert_to(g::text,'UTF8')),'r'||g,1,CASE WHEN g<=5000 THEN now()-interval '2 days' ELSE now() END
FROM generate_series(1,5010) g`, user, s)
	// 1,050 support report occurrences for one account (cap 1,000) and 3 expired ones, in a live group and a dead one.
	exec(`INSERT INTO paperboat.support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,
source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at)
VALUES ($1,'live','paperboat-server','op','http_handler','internal_error','none','none',500,'failed','f.go','f',1,'error',0,now(),now(),1050,now()+interval '7 days'),
($1,'dead','paperboat-server','op','http_handler','internal_error','none','none',500,'failed','f.go','f',2,'error',0,now()-interval '8 days',now()-interval '1 minute',3,now()-interval '1 minute')`, user)
	exec(`INSERT INTO paperboat.support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting)
SELECT 'ret_report_'||$2||'_'||g,$1,'support_'||gen_random_uuid(),CASE WHEN g>1050 THEN 'dead' ELSE 'live' END,'request_'||g,'','dev',
 now()-make_interval(secs=>g),CASE WHEN g>1050 THEN now()-interval '1 minute' ELSE now()+interval '7 days' END,'','disabled'
FROM generate_series(1,1053) g`, user, s)

	// Admissions of an edge that is gone, past and inside the time their late usage reports are accepted.
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id) VALUES($1,$1)`, user)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch) VALUES('ret_gone_edge_'||$1,'test','1.0','e')`, s)
	exec(`INSERT INTO paperboat.usage_accounting_authorities(authority_id,edge_node_id,environment_id,route_id,route_revision,workspace_id,admitted_at,admission_expires_at,retain_until)
SELECT 'ret_authority_'||$1||'_'||g,'ret_gone_edge_'||$1,'e','r',1,$2,now()-interval '20 days',now()-interval '20 days',CASE WHEN g<=600 THEN now()-interval '1 minute' ELSE now()+interval '1 day' END
FROM generate_series(1,603) g`, s, user)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, "ret_gone_edge_"+s)
	})

	cfg := config.Default().Retention
	result, err := Run(ctx, store, cfg)
	if err != nil {
		t.Fatal(err) // every policy's statement ran
	}
	if n := count(`SELECT count(*) FROM paperboat.managed_ssh_operations WHERE user_id=$1`, user); n != 10 || result["managed_ssh_operations"] < 5000 {
		t.Fatalf("managed_ssh_operations: %d left (want the 10 fresh), %d deleted", n, result["managed_ssh_operations"])
	}
	if n := count(`SELECT count(*) FROM paperboat.usage_accounting_authorities WHERE edge_node_id=$1`, "ret_gone_edge_"+s); n != 3 {
		t.Fatalf("usage_accounting_authorities of a retired edge: %d left, want the 3 still accepting reports", n)
	}
	if n := count(`SELECT count(*) FROM paperboat.support_report_occurrences WHERE owner_id=$1`, user); n != cfg.SupportReportsPerAccount {
		t.Fatalf("support_reports: %d left for the account, want its newest %d", n, cfg.SupportReportsPerAccount)
	}
	if n := count(`SELECT count(*) FROM paperboat.support_report_occurrences WHERE owner_id=$1 AND expires_at<now()`, user); n != 0 {
		t.Fatalf("%d expired support reports kept", n)
	}
	if n := count(`SELECT count(*) FROM paperboat.support_report_groups WHERE owner_id=$1 AND fingerprint='dead'`, user); n != 0 {
		t.Fatal("a support report group with no live occurrence was kept")
	}
	if n := count(`SELECT count(*) FROM paperboat.support_report_groups WHERE owner_id=$1 AND fingerprint='live'`, user); n != 1 {
		t.Fatal("the live support report group was deleted")
	}
	if newest := count(`SELECT count(*) FROM paperboat.support_report_occurrences WHERE owner_id=$1 AND id='ret_report_'||$2||'_1'`, user, s); newest != 1 {
		t.Fatal("the account's newest report was deleted")
	}
	// A second pass finds nothing more.
	again, err := Run(ctx, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if again["managed_ssh_operations"] != 0 || again["support_reports_per_account"] != 0 {
		t.Fatalf("second pass deleted again: %v", again)
	}
}

// A deleted team's people, invitations and settings go once the window passes; its row, its billing record and a team
// deleted more recently stay. The table list is checked against the schema, so a new team table must be classified here.
func TestDeletedTeamsAreTrimmedAfterTheirWindowOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	// Every table that names a team is purged here, removed with the team, cascaded from a purged table, or has its own window.
	classified := map[string]string{}
	for _, table := range deletedTeamTables {
		classified[table] = "purged"
	}
	for table, why := range map[string]string{
		"teams": "the tombstone: the name stays so history reads", "billing_workspaces": "billing record", "billing_team_orders": "billing record",
		"team_resource_grants": "cascades from team_members", "team_terminal_session_grants": "cascades from team_members", "team_machine_grants": "cascades from team_members",
		"environment_vault_teams": "removed at deletion", "environment_vault_team_grants": "removed at deletion", "environment_vault_team_members": "removed at deletion",
		"recording_keys": "removed at deletion", "recording_key_grants": "removed at deletion", "session_recordings": "removed at deletion; Recordings window",
		"team_inbox_requests": "InboxRequests window", "browser_access_sessions": "a day after its sign-in ended", "browser_access_transactions": "swept by the next sign-in",
		"browser_machine_credentials": "unused; dropped by the next deploy", "preview_leases": "unused; dropped by the next deploy", "inspector_credentials": "ExpiredCredentials window", "user_machine_access_sessions": "EndedAccessSessions window",
		"user_machine_terminal_sessions": "EndedSessions window", "user_machines": "final-deleted once revoked", "endpoints": "EndedPublications window", "tunnels": "EndedPublications window",
		"workspace_domains": "EndedPublications window", "machine_port_names": "cascades with its machine", "team_config_syncs": "removed as its machine leaves the team, also at deletion (migration 1320)", "machine_exit_offers": "ended as its machine leaves the team",
		"api_tokens": "revoked at deletion; owned by an account", "sign_in_provider_trips": "minutes long; swept by the next sign-in", "recipes": "owned by an account", "environment_named_vaults": "owned by an account's vault",
	} {
		classified[table] = why
	}
	rows, err := store.SQL().QueryContext(ctx, `SELECT DISTINCT table_name FROM information_schema.columns WHERE table_schema='paperboat' AND column_name IN ('team_id','owner_team_id') AND table_name IN (SELECT table_name FROM information_schema.tables WHERE table_schema='paperboat' AND table_type='BASE TABLE')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		if classified[table] == "" {
			t.Errorf("table %s names a team: add it to deletedTeamTables or say here why it stays", table)
		}
	}
	rows.Close()

	s := fmt.Sprint(time.Now().UnixNano())
	user, old, recent := "dt_user_"+s, "dt-old-"+s, "dt-recent-"+s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := store.SQL().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
		return n
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	t.Cleanup(func() {
		deleteDeletedTeamFixture(func(q string, args ...any) { store.SQL().ExecContext(context.Background(), q, args...) }, old)
		deleteDeletedTeamFixture(func(q string, args ...any) { store.SQL().ExecContext(context.Background(), q, args...) }, recent)
	})
	for team, age := range map[string]string{old: "40 days", recent: "5 days"} {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,deleted_at) VALUES($1,$2,1,now()-$3::interval)`, team, user, age)
		insertDeletedTeamRows(t, exec, team, user)
	}
	cfg := config.Default().Retention
	if _, err = Run(ctx, store, cfg); err != nil {
		t.Fatal(err)
	}
	for table, q := range teamRowCounts() {
		if n := count(q, old); n != 0 {
			t.Errorf("%s: a team deleted 40 days ago kept %d rows", table, n)
		}
		if n := count(q, recent); n < 1 {
			t.Errorf("%s: a team deleted 5 days ago lost its rows", table)
		}
	}
	if n := count(`SELECT count(*) FROM paperboat.teams WHERE team_id IN ($1,$2)`, old, recent); n != 2 {
		t.Fatalf("the team rows must stay as tombstones: %d", n)
	}
}

// Every foreign key that would block deleting a node or an installation (no ON DELETE action) is listed, so
// removedSelfhostNodes can check or delete each one and never fail its batch on a node something still holds.
func TestNodeBlockingForeignKeysOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	rows, err := store.SQL().QueryContext(t.Context(), `SELECT c.conrelid::regclass::text||'.'||a.attname FROM pg_constraint c
JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=c.conkey[1]
WHERE c.contype='f' AND c.confrelid IN ('paperboat.control_tunnel_nodes'::regclass,'paperboat.selfhost_installations'::regclass) AND c.confdeltype IN ('a','r') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	want := []string{"runtime_carrier_attachments.edge_node_id", "selfhost_installations.node_id", "tunnel_certificate_edge_distributions.edge_node_id"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("foreign keys that block a node delete: %v, want %v", got, want)
	}
}
