package db_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// latestMigrationVersion is the highest migration number on disk. Version pins
// derive from it so that adding a migration does not require editing the tests.
func latestMigrationVersion(t *testing.T) int64 {
	t.Helper()
	names, err := fs.Glob(os.DirFS("migrations"), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var latest int64
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("migration %s has no numeric version: %v", name, err)
		}
		latest = max(latest, version)
	}
	if latest == 0 {
		t.Fatal("no migrations found")
	}
	return latest
}

// pbh compares the two to refuse a rollback onto a schema the image does not know (paperboat-server schema).
func TestImageSchemaNamesTheNewestAndThePostDeployMigrations(t *testing.T) {
	newest, postDeploy, err := db.ImageSchema()
	if err != nil || newest != latestMigrationVersion(t) {
		t.Fatalf("ImageSchema newest = %d, %v; want %d", newest, err, latestMigrationVersion(t))
	}
	names, _ := fs.Glob(os.DirFS("migrations"), "*.sql")
	var want []int64
	for _, name := range names {
		body, _ := os.ReadFile("migrations/" + name)
		if strings.HasPrefix(string(body), "-- +paperboat post-deploy") {
			prefix, _, _ := strings.Cut(name, "_")
			version, _ := strconv.ParseInt(prefix, 10, 64)
			want = append(want, version)
		}
	}
	slices.Sort(want)
	if fmt.Sprint(postDeploy) != fmt.Sprint(want) {
		t.Fatalf("post-deploy migrations = %v, want %v", postDeploy, want)
	}
}

func TestBaselineSchema(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	var version int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT max(version_id) FROM paperboat.goose_db_version WHERE is_applied`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if latest := latestMigrationVersion(t); version != latest {
		t.Fatalf("schema version = %d, want latest migration %d", version, latest)
	}
	if read, err := db.DatabaseSchemaVersion(ctx, store); err != nil || read != version {
		t.Fatalf("DatabaseSchemaVersion = %d, %v; want %d", read, err, version)
	}
	for _, object := range []string{"users", "teams", "user_machines", "peer_endpoint_certificates", "tunnels", "tunnel_config_generations", "environment_password_vaults", "selfhost_installations", "selfhost_pool_policies"} {
		var exists bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.'||$1) IS NOT NULL`, object).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("missing baseline table %s", object)
		}
	}
	for _, retired := range []string{"polar_events", "peer_session_intents", "peer_signaling_grants", "peer_relay_allocations", "fly_machines", "selfhost_challenges", "selfhost_pairings", "selfhost_pairing_codes", "selfhost_operator_nonces", "selfhost_placements", "selfhost_placement_handoffs"} {
		var exists bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.'||$1) IS NOT NULL`, retired).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatalf("retired table remains: %s", retired)
		}
	}
	for _, column := range []struct{ table, name string }{{"selfhost_installations", "installation_public_key"}, {"selfhost_installations", "scope_kind"}, {"selfhost_installations", "scope_id"}, {"selfhost_installations", "claim_id"}, {"selfhost_installations", "claim_complete"}, {"selfhost_pool_policies", "scope_kind"}, {"selfhost_pool_policies", "scope_id"}, {"control_tunnel_nodes", "tls_spki_sha256"}, {"support_reports", "operation"}, {"support_reports", "correlation_id"}, {"support_reports", "cause"}, {"support_reports", "error_type"}, {"support_reports", "error_chain"}, {"support_reports", "errno"}, {"support_reports", "http_status"}, {"support_reports", "outcome"}, {"support_reports", "severity"}} {
		var exists bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='paperboat' AND table_name=$1 AND column_name=$2)`, column.table, column.name).Scan(&exists); err != nil || !exists {
			t.Fatalf("missing scoped column %s.%s: %v", column.table, column.name, err)
		}
	}
	for _, column := range []struct{ table, name string }{{"user_machines", "setup_mode"}, {"user_machines", "setup_roles"}, {"user_machine_pairings", "authenticated_setup_mode"}, {"config_compare_admissions", "browser_session_id"}, {"config_compare_admissions", "browser_key_sha256"}, {"config_compare_admissions", "ticket_hash"}, {"config_compare_admissions", "ticket_consumed_at"}, {"config_compare_admissions", "origin"}, {"config_compare_admissions", "runtime_host"}, {"config_compare_admissions", "edge_node_id"}, {"config_compare_admissions", "edge_process_epoch"}, {"selfhost_installations", "operator_public_key"}, {"selfhost_pool_policies", "account_id"}} {
		var exists bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='paperboat' AND table_name=$1 AND column_name=$2)`, column.table, column.name).Scan(&exists); err != nil || exists {
			t.Fatalf("retired column %s.%s remains: %v", column.table, column.name, err)
		}
	}
	for _, index := range []string{"user_machine_access_sessions_revocation_expiry", "cli_refresh_tokens_session", "user_machine_terminal_session_operations_pending_created"} {
		var exists bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.'||$1) IS NOT NULL`, index).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Fatalf("missing workload index %s", index)
		}
	}
	var extension bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname='pgcrypto' AND extnamespace='paperboat'::regnamespace)`).Scan(&extension); err != nil {
		t.Fatal(err)
	}
	if extension {
		t.Fatal("unused pgcrypto extension remains in fresh schema")
	}
	if _, err := store.SQL().ExecContext(ctx, `SELECT paperboat.revoke_config_sync_for_environment('migration_probe')`); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentMigrateCallsAreSerialized(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run Postgres migration integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	start := make(chan struct{})
	errs := make(chan error, 4)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- db.Migrate(ctx, store)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate failed: %v", err)
		}
	}
}

func TestTransactionRollsBackOnError(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run Postgres transaction integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("force rollback")
	err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO users (id, workos_subject, primary_email, status)
VALUES ('user_rollback_test', 'workos_rollback_test', 'rollback@example.com', 'active')
ON CONFLICT (id) DO UPDATE SET primary_email = EXCLUDED.primary_email`); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want sentinel", err)
	}
	var exists bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM paperboat.users WHERE id = 'user_rollback_test')`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("rolled back transaction still inserted user")
	}
}

func TestTouchClientSessionThrottlesAndTouchesNullLastUsed(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run Postgres transaction integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	sessionID := "cli_session_touch_test"
	if _, err := store.SQL().Exec(`
INSERT INTO paperboat.users (id, workos_subject, primary_email, status)
VALUES ('user_touch_test', 'workos_touch_test', 'touch@example.com', 'active')
ON CONFLICT (id) DO UPDATE SET primary_email = EXCLUDED.primary_email`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().Exec(`
INSERT INTO paperboat.cli_client_sessions (id, user_id, client_id, client_label, device_type, os, scopes, state, created_at, approved_at, last_used_at)
VALUES ($1, 'user_touch_test', 'paperboat', 'test', 'desktop', 'darwin', ARRAY['machines:read'], 'active', now(), now(), NULL)
ON CONFLICT (id) DO UPDATE SET last_used_at = NULL`, sessionID); err != nil {
		t.Fatal(err)
	}
	queries := store.Queries()
	first := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	if err := queries.TouchClientSession(ctx, dbsqlc.TouchClientSessionParams{ID: sessionID, LastUsedAt: sql.NullTime{Time: first, Valid: true}, TouchIntervalSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	var lastUsed *time.Time
	if err := store.SQL().QueryRowContext(ctx, `SELECT last_used_at FROM paperboat.cli_client_sessions WHERE id = $1`, sessionID).Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if lastUsed == nil || !lastUsed.Equal(first) {
		t.Fatalf("first touch did not set last_used_at: %v", lastUsed)
	}
	second := first.Add(10 * time.Second)
	if err := queries.TouchClientSession(ctx, dbsqlc.TouchClientSessionParams{ID: sessionID, LastUsedAt: sql.NullTime{Time: second, Valid: true}, TouchIntervalSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT last_used_at FROM paperboat.cli_client_sessions WHERE id = $1`, sessionID).Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if lastUsed == nil || !lastUsed.Equal(first) {
		t.Fatalf("touch within the throttle interval rewrote last_used_at: %v", lastUsed)
	}
	third := first.Add(2 * time.Minute)
	if err := queries.TouchClientSession(ctx, dbsqlc.TouchClientSessionParams{ID: sessionID, LastUsedAt: sql.NullTime{Time: third, Valid: true}, TouchIntervalSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT last_used_at FROM paperboat.cli_client_sessions WHERE id = $1`, sessionID).Scan(&lastUsed); err != nil {
		t.Fatal(err)
	}
	if lastUsed == nil || !lastUsed.Equal(third) {
		t.Fatalf("touch after the throttle interval did not rewrite last_used_at: %v", lastUsed)
	}
}
