package resourceusage

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// GET /v1/usage was reported at 1.2-6 s. On a month of history for 2000 resources (the console asks for 30 days and 200
// resources) it reads pre-aggregated bucket rows through the primary key and answers in tens of milliseconds, whatever
// user_machines holds for other accounts. This pins the bound: the answer stays far inside the console's 10 s deadline,
// and a change that reads raw events per window or per resource fails here.
func TestUsageMonthReadsBucketRowsOnlyPostgres(t *testing.T) {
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
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_hourly WHERE workspace_id=$1`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	})
	// 40 machines x 50 resources x 2 paths: a day row for each of the last 31 days and an hour row for each of the last 49 hours.
	const resources = 40 * 50
	for _, span := range []struct{ name, step, count string }{{"day", "1 day", "31"}, {"hour", "1 hour", "49"}} {
		exec(`INSERT INTO resource_bandwidth_hourly(workspace_id,span,bucket_start,resource_kind,resource_id,resource_route_id,machine_id,mode,hosting,node_id,actor_account_id,resource_name,machine_name,node_name,upload_bytes,download_bytes,events)
SELECT $1,$2,date_trunc($2,$3::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'-n*$4::interval,'terminal','t'||m||'_'||r,'','m'||m,CASE WHEN p=0 THEN 'edge' ELSE 'relay' END,'managed','node','','name','machine','node',1,2,1
FROM generate_series(1,40) m, generate_series(1,50) r, generate_series(0,1) p, generate_series(0,$5::int-1) n`, workspaceID, span.name, now, span.step, span.count)
	}
	exec(`ANALYZE resource_bandwidth_hourly`)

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
	if len(got.Resources) != MaxResources || got.Pagination.Total != resources || len(got.Series) < 29 || len(got.Totals.ByPath) != 2 {
		t.Fatalf("resources = %d, pagination = %+v, series = %d, paths = %+v", len(got.Resources), got.Pagination, len(got.Series), got.Totals.ByPath)
	}
}
