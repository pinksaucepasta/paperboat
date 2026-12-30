package db

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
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
		"workspace_edge_set_allows", "workspace_navigation_gated", "workspace_policy_port_rules", "workspace_policy_ports", "workspace_policy_rule_ports", "workspace_policy_service_denied_ports",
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
