package db

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// Ended previews keep their endpoints and assignments for 30 days, so they outnumber what is served by a thousand to one:
// the edge pull's tunnel lookup and the lost-carrier update must read the partial indexes of live rows (587, 588), and the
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
