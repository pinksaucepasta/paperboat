package retention

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Edge usage receipts are deleted by age, in bounded batches. They used to wait for acknowledged_at, which nothing ever
// set: 311,028 receipts (237 MB) piled up in production in five weeks. A receipt inside the window stays, because it
// answers a replay of the same operation.
func TestRetentionDeletesUsageReceiptsPastTheirWindowOnPostgres(t *testing.T) {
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
	prefix := fmt.Sprintf("ret_rcpt_%d_", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_usage_receipts WHERE operation_id LIKE $1`, prefix+"%")
	})
	cfg := config.Default().Retention
	window := cfg.UsageReceipts
	insert := func(label string, count int, age time.Duration) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_usage_receipts
 (operation_id,edge_node_id,counter_epoch,environment_id,route_id,route_revision,direction,observed_bytes,delta_bytes,interval_start,interval_end,created_at)
SELECT $1||$2||'_'||g,'node','epoch','env','route',1,'ingress',0,0,now()-make_interval(secs=>$3::float8),now()-make_interval(secs=>$3::float8),now()-make_interval(secs=>$3::float8)
FROM generate_series(1,$4::int) g`, prefix, label, age.Seconds(), count); err != nil {
			t.Fatal(err)
		}
	}
	// More old receipts than one batch (never acknowledged), a few an hour inside the window, and fresh ones.
	insert("old", cfg.Batch*2+7, window+time.Hour)
	insert("inside", 3, window-time.Hour)
	insert("fresh", 2, time.Minute)
	if _, err := Run(ctx, store, cfg); err != nil {
		t.Fatal(err)
	}
	left := func(label string) (n int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.control_usage_receipts WHERE operation_id LIKE $1`, prefix+label+"_%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := left("old"); got != 0 {
		t.Fatalf("%d receipts past the window (never acknowledged) survived retention", got)
	}
	if left("inside") != 3 || left("fresh") != 2 {
		t.Fatalf("receipts inside the window were deleted: inside %d of 3, fresh %d of 2", left("inside"), left("fresh"))
	}
}

// An edge's running total goes once its admission is gone and the replay window has passed; until both, it stays.
func TestRetentionRemovesUsageCountersOfEndedAdmissions(t *testing.T) {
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
	node := fmt.Sprintf("ret_count_%d", time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.usage_accounting_authorities WHERE edge_node_id=$1`, node)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, node)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, node)
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id) VALUES($1,$1)`, node)
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch) VALUES($1,'test','1.0','e')`, node)
	cfg := config.Default().Retention
	exec(`INSERT INTO paperboat.usage_accounting_authorities(authority_id,edge_node_id,environment_id,route_id,route_revision,workspace_id,admitted_at,admission_expires_at,retain_until)
VALUES($1||'_held',$1,'env','route',1,$1,now()-interval '30 days',now()-interval '29 days',now()+interval '1 day')`, node)
	for authority, age := range map[string]time.Duration{"_held": cfg.UsageReceipts + time.Hour, "_ended": cfg.UsageReceipts + time.Hour, "_recent": cfg.UsageReceipts - time.Hour} {
		exec(`INSERT INTO paperboat.control_usage_counters(edge_node_id,counter_epoch,environment_id,route_id,route_revision,direction,bytes,observed_at,authority_id)
VALUES($1,'epoch','env','route',1,'ingress',5,now()-make_interval(secs=>$3::float8),$1::text||$2::text)`, node, authority, age.Seconds())
	}
	if _, err := Run(ctx, store, cfg); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := store.SQL().QueryRowContext(ctx, `SELECT string_agg(replace(authority_id,$1,''),' ' ORDER BY authority_id) FROM paperboat.control_usage_counters WHERE edge_node_id=$1`, node).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "_held _recent" {
		t.Fatalf("counters left = %q, want those of a held admission and inside the window", left)
	}
}
