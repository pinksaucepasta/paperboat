package resourceusage

import (
	"context"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/usage took 2.3-4.7 s for a workspace with 46,000 resources: the detail query grouped, ranked and sorted every path of
// the window (78,000 wide rows) to return a page of 200. The window is now read once and only the page's resources are
// summed, which takes 0.65 s there. This pins, on a month of 30,000 resources: the plan scans the bucket table once (reading
// it twice doubled the blocks touched and made a cold call take 5 s), and the paths CTE holds the page's rows, not the
// window's (the old query grouped every path there; only that second check separates it). It also bounds the whole read
// far inside the console's 10 s deadline.
func TestUsageDetailQueryReadsTheWindowOncePostgres(t *testing.T) {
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
	now := time.Now().UTC()
	suffix := strings.ReplaceAll(now.Format("150405.000000"), ".", "") + "_shape"
	user, workspaceID := "shape_"+suffix, "personal:shape_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM bandwidth_hourly WHERE workspace_hash=hashtextextended($1,0)`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	})
	// 30 machines x 1000 resources x 2 paths, a day row for each of the last 3 days.
	const resources = 30 * 1000
	for _, span := range []struct{ name, step, count string }{{"day", "1 day", "3"}} {
		exec(`WITH paths AS MATERIALIZED (
 INSERT INTO bandwidth_paths(id,last_seen,workspace_id,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,resource_name,machine_name,node_name)
 SELECT gen_random_uuid(),current_date,$1,'terminal','t'||m||'_'||r,'','m'||m,CASE WHEN p=0 THEN 'edge' ELSE 'relay' END,'managed','node','','name','machine','node'
 FROM generate_series(1,30) m, generate_series(1,1000) r, generate_series(0,1) p RETURNING id
) INSERT INTO bandwidth_hourly(workspace_hash,bucket_start,path_id,upload_bytes,download_bytes,last_end,events,is_day)
SELECT hashtextextended($1,0),day,id,1,2,day,1,true
FROM paths, generate_series(0,$5::int-1) n, LATERAL (SELECT date_trunc($2,$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'-n*$4::interval AS day) d`, workspaceID, span.name, now, span.step, span.count)
	}
	exec(`ANALYZE bandwidth_hourly, bandwidth_paths`)

	service := New(store)
	start := time.Now()
	got, err := service.Get(ctx, user, workspace.Scope{ID: "personal"}, Query{Start: now.Add(-30 * 24 * time.Hour), End: now, Limit: MaxResources})
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("a 30-day usage read over %d resources took %s", resources, took)
	if took > 3*time.Second {
		t.Fatalf("a 30-day usage read over %d resources took %s", resources, took)
	}
	if len(got.Resources) != MaxResources || got.Pagination.Total != resources || len(got.Series) < 2 || len(got.Totals.ByPath) != 2 {
		t.Fatalf("resources = %d, pagination = %+v, series = %d, paths = %+v", len(got.Resources), got.Pagination, len(got.Series), got.Totals.ByPath)
	}

	rows, err := store.SQL().QueryContext(ctx, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) "+detailQuery,
		workspaceID, now.Add(-30*24*time.Hour), now, "", "", "", "", false, "", false, "", "", MaxResources, 0, MaxPaths, 0, "day")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// Each read of the window scans the hour and day bucket table in at most three branches, and once for each partial edge hour (usageSource).
	// At least one scan: a plan that names the table differently would otherwise pass this check without counting anything.
	if n := len(regexp.MustCompile(`(?:Seq Scan|Index Scan|Index Only Scan|Bitmap Heap Scan)(?: using \S+)? on bandwidth_hourly\b`).FindAllString(plan.String(), -1)); n < 1 || n > 5 {
		t.Fatalf("the detail query scans the bucket table %d times, want 1 to 5 (the window once):\n%s", n, plan.String())
	}
	m := regexp.MustCompile(`CTE paths\n\s+->\s+[^\n]*actual rows=(\d+)`).FindStringSubmatch(plan.String())
	if m == nil {
		t.Fatalf("no paths CTE in the plan:\n%s", plan.String())
	}
	if n, _ := strconv.Atoi(m[1]); n > MaxResources*MaxPaths {
		t.Fatalf("the paths CTE grouped %d rows for a page of %d resources:\n%s", n, MaxResources, plan.String())
	}
}
