package hosthealth

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestLatestReportReplacesThePreviousOneAndBadReportsAreRefusedPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `DELETE FROM host_health_reports`); err != nil {
		t.Fatal(err)
	}
	s := NewService(store)
	for _, payload := range []string{`{"hosts":1}`, `{"hosts":2}`} {
		if err := s.Ingest(ctx, Report{Source: "hosts", Payload: json.RawMessage(payload)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []Report{
		{Source: "other", Payload: json.RawMessage(`{}`)},
		{Source: "hosts", Payload: json.RawMessage(`[1]`)},
		{Source: "hosts", Payload: json.RawMessage(`null`)},
		{Source: "hosts", Payload: json.RawMessage(`{"x":"` + strings.Repeat("a", maxPayload) + `"}`)},
		{Source: "hosts"},
	} {
		if err := s.Ingest(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("report %.40s: err = %v, want ErrInvalid", bad.Payload, err)
		}
	}
	if err := s.Ingest(ctx, Report{Source: "deploy", Payload: json.RawMessage(`{"ok":false}`)}); err != nil {
		t.Fatal(err)
	}
	entries, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[2].Source != "ports" || entries[0].Source != "deploy" || entries[1].Source != "hosts" || string(entries[1].Payload) != `{"hosts": 2}` {
		t.Fatalf("snapshot = %+v; want deploy, the second hosts report and the port pools", entries)
	}

	// 40 numbers in use, one released today (still held) and one released two days ago, in a pool of Paperboat's; a self-hoster's pool is not listed.
	const pool = "paperboat-health-test"
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM tunnel_public_ports WHERE tunnel_id='tun_health_test'`)
	})
	if _, err := store.Pool().Exec(ctx, `INSERT INTO tunnel_public_ports(port,pool,tunnel_id,owner,released_at)
SELECT 10000+n,$1,'tun_health_test','account:health',CASE n WHEN 40 THEN now() WHEN 41 THEN now()-interval '2 days' END FROM generate_series(0,41) n
UNION ALL SELECT 10000,'account:health-test','tun_health_test','account:health',NULL`, pool); err != nil {
		t.Fatal(err)
	}
	if entries, err = s.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	var ports struct{ Pools map[string]PortPool }
	if err := json.Unmarshal(entries[2].Payload, &ports); err != nil {
		t.Fatal(err)
	}
	if _, own := ports.Pools["account:health-test"]; own || ports.Pools[pool] != (PortPool{Percent: 0.1, Level: "normal"}) {
		t.Fatalf("port pools = %+v", ports.Pools)
	}
}

func TestPortPoolLevels(t *testing.T) {
	for used, want := range map[int]PortPool{34900: {69.8, "normal"}, 35000: {70, "warning"}, 45000: {90, "critical"}} {
		if got := portPool(used); got != want {
			t.Errorf("%d numbers: %+v, want %+v", used, got, want)
		}
	}
}
