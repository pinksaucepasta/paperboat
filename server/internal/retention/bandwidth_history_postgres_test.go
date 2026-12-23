package retention

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestBandwidthHistoryExpiresInBatchesWithoutNewReportsPostgres(t *testing.T) {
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
	const workspace = "personal:bandwidth_retention"
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.bandwidth_hourly WHERE workspace_hash=hashtextextended($1,0)`, workspace)
	})
	cfg := config.Default().Retention
	cfg.Batch = 2
	const historyWindow = 90 * 24 * time.Hour
	if _, err := store.Pool().Exec(ctx, `SELECT paperboat.record_bandwidth('bandwidth_retention_'||g,$1,'preview','preview','preview','','','','edge','managed','','',g,0,stamp,stamp,NULL)
 FROM generate_series(1,6) g CROSS JOIN LATERAL
 (SELECT now()-make_interval(secs=>$2::float8)+CASE WHEN g<6 THEN '-1 hour' ELSE '1 hour' END::interval stamp) v`,
		workspace, historyWindow.Seconds()); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, store, cfg); err != nil {
		t.Fatal(err)
	}
	// The reports themselves are past the exact window; of their hours only the one inside the history window stays (6 bytes).
	var rows, upload int64
	if err := store.Pool().QueryRow(ctx, `SELECT count(*),coalesce(sum(upload_bytes),0)
 FROM paperboat.bandwidth_hourly WHERE workspace_hash=hashtextextended($1,0) AND NOT is_day`, workspace).Scan(&rows, &upload); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || upload != 6 {
		t.Fatalf("remaining %d rows with %d bytes, want only the in-window report (1 row, 6 bytes)", rows, upload)
	}
}
