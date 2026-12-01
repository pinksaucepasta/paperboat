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

// The Machines page asks for a billing period with limit=200 and the console gives the call 10 seconds. Re-reading the
// window once per listed resource took longer than that on a busy workspace, so the bandwidth cards never loaded. One
// pass over this history takes about a second; one rescan per resource and path list takes many times the deadline.
func TestLargeHistoryFullPageAnswersWithinTheConsoleDeadlinePostgres(t *testing.T) {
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
	suffix := strings.ReplaceAll(now.Format("150405.000000"), ".", "") + "_large"
	user, workspaceID := "large_"+suffix, "personal:large_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_events WHERE workspace_id=$1`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	})
	const resources, events = 201, 1000
	// One machine owns every resource, each resource has a relay and an edge path, and every event is 1 byte up, 2 down.
	exec(`INSERT INTO resource_bandwidth_events(operation_id,workspace_id,resource_kind,resource_id,resource_name,machine_id,machine_name,mode,hosting,node_id,node_name,upload_bytes,download_bytes,interval_start,interval_end)
SELECT $1||'-'||r||'-'||n,$2,'preview','r'||lpad(r::text,3,'0'),'name','m_'||$1,'machine',CASE WHEN n%2=0 THEN 'edge' ELSE 'relay' END,'managed','node','node',1,2,
 $3::timestamptz-make_interval(secs=>n+1),$3::timestamptz-make_interval(secs=>n)
FROM generate_series(1,$4::int) r, generate_series(1,$5::int) n`, suffix, workspaceID, now, resources, events)
	exec(`ANALYZE resource_bandwidth_events`)

	service := New(store)
	read := func(q Query) Result {
		t.Helper()
		q.Start, q.End = now.Add(-24*time.Hour), now
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		started := time.Now()
		got, err := service.Get(deadline, user, workspace.Scope{ID: "personal"}, q)
		if err != nil {
			t.Fatalf("usage over %d events after %s: %v", resources*events, time.Since(started), err)
		}
		t.Logf("usage over %d events took %s", resources*events, time.Since(started))
		return got
	}
	got := read(Query{Limit: MaxResources})
	// A replay after a serialization failure at commit answers the same page, not every row twice.
	restore := db.InjectCommitSerializationFailures(1)
	replayed := read(Query{Limit: MaxResources})
	restore()
	if len(replayed.Resources) != len(got.Resources) || replayed.Coverage.Note != got.Coverage.Note {
		t.Fatalf("replayed page: %d resources (want %d), note %q (want %q)", len(replayed.Resources), len(got.Resources), replayed.Coverage.Note, got.Coverage.Note)
	}
	if got.Totals.Upload != resources*events || got.Totals.Download != 2*resources*events || len(got.Totals.ByPath) != 2 {
		t.Fatalf("totals = %+v", got.Totals)
	}
	if len(got.Resources) != MaxResources || got.Pagination.Total != resources || got.Pagination.NextOffset == nil {
		t.Fatalf("resources = %d, pagination = %+v", len(got.Resources), got.Pagination)
	}
	for _, r := range got.Resources {
		if r.Upload != events || r.Download != 2*events || len(r.Paths) != 2 || r.Paths[0].Mode != "edge" || r.Paths[0].Upload != events/2 || r.Paths[1].Mode != "relay" || r.PathPagination.Total != 2 {
			t.Fatalf("resource = %+v", r)
		}
	}
	second := read(Query{Limit: 1, Offset: 200, PathLimit: 1, PathOffset: 1})
	if len(second.Resources) != 1 || second.Resources[0].ID != "r201" || len(second.Resources[0].Paths) != 1 || second.Resources[0].Paths[0].Mode != "relay" || second.Resources[0].PathPagination.Total != 2 || second.Pagination.Total != resources {
		t.Fatalf("last page = %+v %+v", second.Resources, second.Pagination)
	}
	// A path page past the end still lists the resource; a resource page past the end still reports the total.
	if past := read(Query{Limit: 1, PathOffset: 2147483647}); len(past.Resources) != 1 || len(past.Resources[0].Paths) != 0 || past.Resources[0].PathPagination.Total != 2 {
		t.Fatalf("path page past the end = %+v", past.Resources)
	}
	if past := read(Query{Limit: 50, Offset: 500}); len(past.Resources) != 0 || past.Pagination.Total != resources || past.Pagination.NextOffset != nil {
		t.Fatalf("page past the end = %+v %+v", past.Resources, past.Pagination)
	}
}
