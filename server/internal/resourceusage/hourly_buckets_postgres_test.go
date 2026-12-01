package resourceusage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The native ingest's own upsert: a report is cumulative per operation id, so a replay or an older copy changes nothing.
const hourlyTestUpsert = `INSERT INTO resource_bandwidth_events(operation_id,workspace_id,resource_kind,resource_id,resource_name,machine_id,machine_name,mode,hosting,node_id,node_name,upload_bytes,download_bytes,interval_start,interval_end,resource_route_id,actor_account_id)
VALUES($1,$2,'preview',$3,$3,'m1','machine',$4,'managed','n1','node',$5,$6,$7::timestamptz-interval '30 seconds',$7,'',$8)
ON CONFLICT(operation_id) DO UPDATE SET actor_account_id=coalesce(resource_bandwidth_events.actor_account_id,EXCLUDED.actor_account_id),upload_bytes=greatest(resource_bandwidth_events.upload_bytes,EXCLUDED.upload_bytes),download_bytes=greatest(resource_bandwidth_events.download_bytes,EXCLUDED.download_bytes),interval_end=greatest(resource_bandwidth_events.interval_end,EXCLUDED.interval_end)`

func openHourlyStore(t *testing.T) (*db.DB, context.Context, string, string) {
	t.Helper()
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
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(time.Now().UTC().Format("150405.000000"), ".", "") + "_" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_"))
	if len(suffix) > 60 {
		suffix = suffix[:60]
	}
	user, workspaceID := "hourly_"+suffix, "personal:hourly_"+suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_events WHERE workspace_id=$1`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_hourly WHERE workspace_id=$1`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	})
	return store, ctx, user, workspaceID
}

type hourlyTotals struct{ rows, up, down, events int64 }

func bucketTotals(t *testing.T, store *db.DB, ctx context.Context, workspaceID string) hourlyTotals {
	t.Helper()
	var got hourlyTotals
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*),coalesce(sum(upload_bytes),0),coalesce(sum(download_bytes),0),coalesce(sum(events),0) FROM resource_bandwidth_hourly WHERE workspace_id=$1 AND span='hour'`, workspaceID).Scan(&got.rows, &got.up, &got.down, &got.events); err != nil {
		t.Fatal(err)
	}
	return got
}

// Every bucket equals the raw events of its hour and keys: the read path can take either.
func assertBucketsMatchRaw(t *testing.T, store *db.DB, ctx context.Context, workspaceID string) {
	t.Helper()
	var mismatched int
	for _, span := range []string{"hour", "day"} {
		if err := store.SQL().QueryRowContext(ctx, `WITH raw AS (
 SELECT date_trunc($2,interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,coalesce(actor_account_id,'') actor_account_id,
 sum(upload_bytes) up,sum(download_bytes) down,count(*) events FROM resource_bandwidth_events WHERE workspace_id=$1 GROUP BY 1,2,3,4,5,6,7,8,9
), buckets AS (
 SELECT bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,upload_bytes up,download_bytes down,events FROM resource_bandwidth_hourly WHERE workspace_id=$1 AND span=$2
) SELECT count(*) FROM (SELECT * FROM raw EXCEPT SELECT * FROM buckets UNION ALL SELECT * FROM buckets EXCEPT SELECT * FROM raw) d`, workspaceID, span).Scan(&mismatched); err != nil {
			t.Fatal(err)
		}
		if mismatched != 0 {
			t.Fatalf("%d %s bucket rows differ from the raw events", mismatched, span)
		}
	}
}

func TestHourlyBucketsCountAReportOnceAndOnlyItsGrowthPostgres(t *testing.T) {
	store, ctx, _, workspaceID := openHourlyStore(t)
	at := time.Now().UTC().Truncate(time.Hour).Add(-2*time.Hour + 10*time.Minute)
	exec := func(op string, up, down int64, end time.Time, actor any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, hourlyTestUpsert, op, workspaceID, "r1", "relay", up, down, end, actor); err != nil {
			t.Fatal(err)
		}
	}
	exec("op1", 100, 10, at, nil)
	if got := bucketTotals(t, store, ctx, workspaceID); got != (hourlyTotals{1, 100, 10, 1}) {
		t.Fatalf("after first report = %+v", got)
	}
	// A replay of the same report, and an older smaller copy, add nothing.
	exec("op1", 100, 10, at, nil)
	exec("op1", 50, 5, at, nil)
	if got := bucketTotals(t, store, ctx, workspaceID); got != (hourlyTotals{1, 100, 10, 1}) {
		t.Fatalf("after replays = %+v, want unchanged", got)
	}
	// A cumulative report adds only its growth.
	exec("op1", 160, 12, at.Add(time.Minute), nil)
	if got := bucketTotals(t, store, ctx, workspaceID); got != (hourlyTotals{1, 160, 12, 1}) {
		t.Fatalf("after growth = %+v", got)
	}
	// A later end that crosses the hour moves the event to the next bucket; the old bucket goes when it is empty.
	exec("op1", 170, 12, at.Add(55*time.Minute), nil)
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	if got := bucketTotals(t, store, ctx, workspaceID); got != (hourlyTotals{1, 170, 12, 1}) {
		t.Fatalf("after hour move = %+v", got)
	}
	// The member becoming known moves it to the member's bucket.
	user := strings.TrimPrefix(workspaceID, "personal:")
	exec("op1", 170, 12, at.Add(55*time.Minute), user)
	exec("op2", 1, 1, at, nil)
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	if got := bucketTotals(t, store, ctx, workspaceID); got != (hourlyTotals{2, 171, 13, 2}) {
		t.Fatalf("after member = %+v", got)
	}
}

func TestHourlyBucketsLoseNoUpdateUnderConcurrentIngestPostgres(t *testing.T) {
	store, ctx, _, workspaceID := openHourlyStore(t)
	at := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour + 30*time.Minute)
	const writers, reports = 16, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for r := 0; r < reports; r++ {
				// Every writer also replays one shared report and grows its own: dedupe and growth under contention.
				for _, op := range []string{fmt.Sprintf("w%d-%d", w, r), "shared"} {
					if _, err := store.SQL().ExecContext(ctx, hourlyTestUpsert, op, workspaceID, "r1", "edge", int64(r+1), int64(1), at, nil); err != nil {
						errs <- err
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	// Each writer's own reports sum 1..25 = 325 up; the shared report ends at its largest value, 25.
	if got := bucketTotals(t, store, ctx, workspaceID); got.up != writers*325+reports || got.down != writers*reports+1 || got.events != writers*reports+1 {
		t.Fatalf("totals = %+v", got)
	}
}

// Whole hours come from the buckets and the partial edge hours from the raw events, so any window, aligned or not, reads
// what the raw events alone sum to; the retention rollup leaves buckets and reads unchanged.
func TestUsageReadsBucketsWithExactEdgeHoursPostgres(t *testing.T) {
	store, ctx, user, workspaceID := openHourlyStore(t)
	base := time.Now().UTC().Truncate(time.Hour).Add(-6 * time.Hour)
	var want int64
	for i := 0; i < 6*12; i++ { // every 5 minutes for 6 hours
		end := base.Add(time.Duration(i)*5*time.Minute + 2*time.Minute)
		mode := []string{"relay", "edge", "direct"}[i%3]
		if _, err := store.SQL().ExecContext(ctx, hourlyTestUpsert, fmt.Sprintf("e%d", i), workspaceID, fmt.Sprintf("r%d", i%4), mode, int64(i+1), int64(2*(i+1)), end, nil); err != nil {
			t.Fatal(err)
		}
		want += int64(i + 1)
	}
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	service := New(store)
	raw := func(start, end time.Time) (up int64) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(upload_bytes),0) FROM resource_bandwidth_events WHERE workspace_id=$1 AND interval_end>=$2 AND interval_end<$3`, workspaceID, start, end).Scan(&up); err != nil {
			t.Fatal(err)
		}
		return up
	}
	read := func(start, end time.Time) Result {
		t.Helper()
		got, err := service.Get(ctx, user, workspace.Scope{ID: "personal"}, Query{Start: start, End: end, Limit: MaxResources})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	windows := [][2]time.Time{
		{base, base.Add(6 * time.Hour)},                                                  // aligned: buckets only
		{base.Add(17 * time.Minute), base.Add(5*time.Hour + 43*time.Minute)},             // both edges partial
		{base.Add(2*time.Hour + 5*time.Minute), base.Add(2*time.Hour + 40*time.Minute)},  // inside one hour
		{base.Add(-90 * time.Minute), base.Add(time.Hour + 7*time.Minute)},               // UTC hour boundary inside, start outside the data
		{base.Add(3*time.Hour + 30*time.Minute), base.Add(4*time.Hour + 30*time.Minute)}, // half-hour offset zone (e.g. IST) local hour
	}
	before := make([]string, len(windows))
	for i, w := range windows {
		got := read(w[0], w[1])
		if r := raw(w[0], w[1]); got.Totals.Upload != r {
			t.Fatalf("window %d: totals %d, raw events sum %d", i, got.Totals.Upload, r)
		}
		var resources, series int64
		for _, r := range got.Resources {
			resources += r.Upload
		}
		for _, p := range got.Series {
			series += p.Upload
		}
		if resources != got.Totals.Upload || series != got.Totals.Upload {
			t.Fatalf("window %d: resources %d, series %d, totals %d", i, resources, series, got.Totals.Upload)
		}
		encoded, _ := json.Marshal(got)
		before[i] = string(encoded)
	}
	if got := read(base, base.Add(6*time.Hour)); got.Totals.Upload != want {
		t.Fatalf("whole window = %d, want %d", got.Totals.Upload, want)
	}
	// The retention rollup compacts raw rows into rollup:* rows: buckets and reads stay the same.
	bucketsBefore := bucketTotals(t, store, ctx, workspaceID)
	cfg := config.Default().Retention
	if _, err := retention.Run(ctx, store, cfg); err != nil {
		t.Fatal(err)
	}
	if got := bucketTotals(t, store, ctx, workspaceID); got != bucketsBefore {
		t.Fatalf("buckets after retention = %+v, before %+v", got, bucketsBefore)
	}
	for i, w := range windows {
		encoded, _ := json.Marshal(read(w[0], w[1]))
		if string(encoded) != before[i] {
			t.Fatalf("window %d changed after retention:\nbefore %s\nafter  %s", i, before[i], encoded)
		}
	}
}

// Windows over 48 hours read whole UTC days from day rows; shorter ones only hour rows, so every series point (by day or
// by hour) still equals the raw events of that day or hour.
func TestUsageDayAndHourSeriesMatchRawEventsPostgres(t *testing.T) {
	store, ctx, user, workspaceID := openHourlyStore(t)
	now := time.Now().UTC()
	base := now.Truncate(24 * time.Hour).Add(-4 * 24 * time.Hour)
	for i := 0; base.Add(time.Duration(i) * 25 * time.Minute).Before(now.Add(-time.Minute)); i++ {
		end := base.Add(time.Duration(i) * 25 * time.Minute)
		if _, err := store.SQL().ExecContext(ctx, hourlyTestUpsert, fmt.Sprintf("d%d", i), workspaceID, fmt.Sprintf("r%d", i%3), []string{"relay", "edge"}[i%2], int64(i+1), int64(1), end, nil); err != nil {
			t.Fatal(err)
		}
	}
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	service := New(store)
	for i, w := range [][2]time.Time{
		{base.Add(7*time.Hour + 13*time.Minute), now},                                     // > 48 h: day series, day rows inside
		{base.Add(24 * time.Hour), base.Add(72 * time.Hour)},                              // exactly 48 h: hour series
		{base.Add(20*time.Hour + 41*time.Minute), base.Add(67*time.Hour + 3*time.Minute)}, // 46 h over a whole UTC day
	} {
		got, err := service.Get(ctx, user, workspace.Scope{ID: "personal"}, Query{Start: w[0], End: w[1], Limit: MaxResources})
		if err != nil {
			t.Fatal(err)
		}
		bucket := "hour"
		if w[1].Sub(w[0]) > 48*time.Hour {
			bucket = "day"
		}
		rows, err := store.SQL().QueryContext(ctx, `SELECT date_trunc($4,interval_end AT TIME ZONE 'UTC') AT TIME ZONE 'UTC',sum(upload_bytes) FROM resource_bandwidth_events
 WHERE workspace_id=$1 AND interval_end>=$2 AND interval_end<$3 GROUP BY 1 ORDER BY 1`, workspaceID, w[0], w[1], bucket)
		if err != nil {
			t.Fatal(err)
		}
		want := map[time.Time]int64{}
		var total int64
		for rows.Next() {
			var at time.Time
			var up int64
			if err := rows.Scan(&at, &up); err != nil {
				t.Fatal(err)
			}
			want[at.UTC()] = up
			total += up
		}
		rows.Close()
		if got.Totals.Upload != total || len(got.Series) != len(want) {
			t.Fatalf("window %d: totals %d (raw %d), %d points (raw %d)", i, got.Totals.Upload, total, len(got.Series), len(want))
		}
		for _, p := range got.Series {
			if want[p.Start.UTC()] != p.Upload {
				t.Fatalf("window %d: point %s = %d, raw %d", i, p.Start, p.Upload, want[p.Start.UTC()])
			}
		}
	}
}
