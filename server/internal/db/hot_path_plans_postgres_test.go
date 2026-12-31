package db

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// Ended temporary tunnels keep their endpoints and assignments for 30 days, so they outnumber what is served by a thousand to one:
// the edge pull's tunnel lookup and the lost-carrier update must read the partial indexes of live rows (588, 589), and the
// takedown list a banned owner's rows by owner.
func TestLiveEndpointLookupsUseLiveIndexesOnPostgres(t *testing.T) {
	store := hotPathStore(t)
	tx, err := store.SQL().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	for index, query := range map[string]string{
		"endpoint_edge_assignments_carrier_ready": `UPDATE paperboat.endpoint_edge_assignments SET observed_ready=false WHERE edge_node_id='n' AND edge_process_epoch='e' AND carrier_session_id='s' AND observed_ready`,
		"endpoints_active_tunnel":                 `SELECT id FROM paperboat.endpoints WHERE tunnel_id='t' AND kind='tunnel' AND desired_state='active'`,
		"endpoints_account":                       `SELECT id FROM paperboat.endpoints WHERE account_id='a'`,
		"endpoints_owner_team":                    `SELECT id FROM paperboat.endpoints WHERE owner_team_id='t'`,
	} {
		rows, err := tx.QueryContext(t.Context(), "EXPLAIN "+query)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan.String(), index) {
			t.Errorf("%s\ndoes not use %s:\n%s", query, index, plan.String())
		}
	}
}

// A SQL function with a sublink is parsed and planned again for every calling statement (170-1,090 us for these, 20-45 us
// with a kept plan). Replacing one as LANGUAGE sql in a later migration brings that back.
func TestHotAccessFunctionsKeepTheirPlansOnPostgres(t *testing.T) {
	store := hotPathStore(t)
	hot := []string{"machine_capability_allowed", "machine_management_allowed", "machine_policy_denied_ports", "machine_policy_denies", "machine_policy_denies_port",
		"machines_audience_accounts", "peer_mesh_signal",
		"peer_network_access_sessions", "peer_network_config_compares", "peer_network_recording_admissions", "publish_machines_audience", "waited_topics", "node_pool_eligible", "node_preview_eligible",
		"team_machine_bound_for", "team_machine_capability_allowed", "team_member_sso_ok", "team_paid_entitled",
		"workspace_edge_set_allows", "workspace_navigation_gated", "workspace_policy_ports", "workspace_policy_rule_ports",
		"workspace_publisher_host_capability_allowed", "workspace_tunnel_stands"}
	rows, err := store.SQL().QueryContext(t.Context(), `SELECT p.proname FROM pg_proc p JOIN pg_language l ON l.oid=p.prolang
WHERE p.pronamespace='paperboat'::regnamespace AND l.lanname='plpgsql' AND 'plan_cache_mode=force_generic_plan'=ANY(p.proconfig)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cached []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		cached = append(cached, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range hot {
		if !slices.Contains(cached, name) {
			t.Errorf("%s is planned again on every call", name)
		}
	}
}

func hotPathStore(t *testing.T) *DB {
	t.Helper()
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
	if err := Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

// Ended tunnels only ever grow in number: a page of them is found with a heap of the page's size, never by ordering them all.
func TestAPageOfManyEndedTunnelsIsAllThatIsOrderedOnPostgres(t *testing.T) {
	store := hotPathStore(t)
	actor := "ended_page_" + fmt.Sprint(time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.tunnels WHERE account_id=$1`, actor)
		exec(`DELETE FROM paperboat.user_machines WHERE user_id=$1`, actor)
		exec(`DELETE FROM paperboat.users WHERE id=$1`, actor)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, actor)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) SELECT $1||'_m'||g,$1,$1||'_m'||g,'m'||g,'linux','amd64','/w','online','occupied',true,1 FROM generate_series(0,2) g`, actor)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,deleted_at)
 SELECT $1||'_t'||g,$1,'t'||g,'deleted','endpoint_'||gen_random_uuid(),'https://'||replace($1,'_','-')||'-'||g||'.example.test',$1||'_m'||g%3,$1,now()-g*interval '1 second',now() FROM generate_series(1,3000) g`, actor)
	exec(`ANALYZE paperboat.tunnels`)

	cfg := store.Pool().Config().ConnConfig.Copy()
	var plans strings.Builder
	cfg.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { plans.WriteString(notice.Message + "\n") }
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, setting := range []string{`LOAD 'auto_explain'`, `SET auto_explain.log_min_duration=0`, `SET auto_explain.log_analyze=on`, `SET auto_explain.log_nested_statements=on`, `SET client_min_messages=log`} {
		if _, err := conn.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	page, err := dbsqlc.New(conn).ListTunnelPageV1(t.Context(), dbsqlc.ListTunnelPageV1Params{AccountID: actor, State: "deleted", RowLimit: 51})
	if err != nil || len(page.Ids) != 51 || page.Total != 3000 || page.Ids[0] != actor+"_t1" {
		t.Fatalf("page of %d, total %d, %v", len(page.Ids), page.Total, err)
	}
	sorts := regexp.MustCompile(`Sort  \(cost=[^)]*\) \(actual time=\S+ rows=(\d+)`).FindAllStringSubmatch(plans.String(), -1)
	if len(sorts) == 0 {
		t.Fatalf("no plan of the list came back:\n%s", plans.String())
	}
	for _, sorted := range sorts {
		if rows, _ := strconv.Atoi(sorted[1]); rows > 51 {
			t.Errorf("ordered %d tunnels for a page of 51:\n%s", rows, plans.String())
		}
	}
}
