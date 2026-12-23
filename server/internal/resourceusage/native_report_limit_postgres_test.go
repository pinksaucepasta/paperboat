package resourceusage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The limit of reports per machine and minute is checked on every new report, from that machine's own rows: at 30,000 machines
// the check read every machine's reports of the minute (2.5 ms instead of 0.1 ms), as the statistics never know the last minute.
func TestReportLimitReadsOnlyTheMachinesOwnReportsPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	x := fmt.Sprint(time.Now().UnixNano())
	minute := time.Now().UTC().Truncate(time.Minute)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM bandwidth_events WHERE workspace_hash=hashtextextended('limit_'||$1,0)`, x)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM bandwidth_paths WHERE workspace_id='limit_'||$1`, x)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM bandwidth_hourly WHERE workspace_hash=hashtextextended('limit_'||$1,0)`, x)
	})
	fill := func(machine string, rows int, at time.Time) {
		exec(`INSERT INTO bandwidth_events SELECT gen_random_uuid(),bandwidth_key('limit'||$1::text),hashtextextended('limit_'||$1::text,0),hashtextextended($2||CASE WHEN $2='' THEN g::text||$1 ELSE '' END,0),1,1,$4::timestamptz,$4::timestamptz+interval '30 seconds' FROM generate_series(1,$3::int) g`, x, machine, rows, at)
	}
	fill("", 5000, minute.Add(-10*time.Minute))
	exec(`ANALYZE bandwidth_events`)
	fill("", 5000, minute) // reported since the statistics were taken

	record := func(machine, operation string) (added sql.NullInt64, read int64) {
		t.Helper()
		tx, err := store.SQL().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		// Without bitmap scans the planner reads the whole table as soon as it expects a large part of it.
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_bitmapscan=off`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT record_native_bandwidth($1,$2,'ssh',$3,$3,'',$3,$3,'direct','none','','',10,5,$4,$5,NULL)`, operation, "limit_"+x, machine, minute, minute.Add(20*time.Second)).Scan(&added); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(seq_tup_read,0)+coalesce(idx_tup_fetch,0) FROM pg_stat_xact_user_tables WHERE relid='bandwidth_events'::regclass`).Scan(&read); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return added, read
	}
	machine := "limit_m_" + x
	if added, read := record(machine, "limit_a_"+x); added.Int64 != 15 || read > 100 {
		t.Fatalf("a machine's first report of the minute added %v bytes and read %d reports, want 15 and its own only", added, read)
	}
	fill(machine, 8191, minute)
	if added, _ := record(machine, "limit_b_"+x); added.Valid {
		t.Fatalf("report 8193 of a minute was recorded (%d bytes)", added.Int64)
	}
	if added, _ := record(machine, "limit_a_"+x); !added.Valid || added.Int64 != 0 {
		t.Fatalf("a replay at the limit answered %v, want 0 bytes added", added)
	}
}
