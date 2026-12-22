package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// An index on a column that every heartbeat moves makes each heartbeat rewrite every index of the table, and the dead
// entries keep autovacuum on it, which discards the cached plans of every connection (migrations 690 and 691).
func TestHeartbeatUpdatesStayInPageOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	for table, moving := range map[string][]string{
		"control_tunnel_nodes":             {"last_heartbeat_at", "registry_expires_at", "capacity_observed_at", "capacity_used", "version", "updated_at", "observation"},
		"user_machine_update_observations": {"observed_at", "updated_at"},
		"user_machines":                    {"last_seen_at", "updated_at"},
		"peer_network_identities":          {"endpoints_published_at"},
	} {
		var indexed []string
		if err := store.Pool().QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT a.attname::text),'{}') FROM pg_index i
 JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=ANY(i.indkey::int2[]) WHERE i.indrelid=('paperboat.'||$1)::regclass AND a.attname::text=ANY($2)`, table, moving).Scan(&indexed); err != nil {
			t.Fatal(err)
		}
		if len(indexed) != 0 {
			t.Errorf("%s: %s moves with every heartbeat and is in an index", table, strings.Join(indexed, ", "))
		}
	}
	var options string
	if err := store.Pool().QueryRow(ctx, `SELECT array_to_string(reloptions,',') FROM pg_class WHERE oid='paperboat.control_tunnel_nodes'::regclass`).Scan(&options); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(options, "autovacuum_analyze_threshold=5000") || !strings.Contains(options, "fillfactor=50") {
		t.Errorf("control_tunnel_nodes options %q", options)
	}
}
