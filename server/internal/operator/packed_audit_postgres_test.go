package operator

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The operator's audit search with its totals and pages, one resource's events and an account's addresses say the same
// before and after the events are packed.
func TestOperatorAuditReadsReachPackedEvents(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := t.Context()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`TRUNCATE audit_events,audit_chunks`)
	defer exec(`TRUNCATE audit_events,audit_chunks`)
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES('po_1','po_1','po_1@example.test','active'),('po_2','po_2','po_2@example.test','active') ON CONFLICT DO NOTHING`)
	audittest.Log{Workspaces: []string{"team:a", "team:b", "personal:po_1", ""}, Accounts: []string{"po_1", "po_2"}, Events: 1500, Days: 100}.Seed(t, store)
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at)
 SELECT 'login_'||g,'po_1','user',(ARRAY['auth.login','auth.client.approved'])[1+g%2],'user','po_1','198.51.100.'||g%30,now()-g*interval '1 day' FROM generate_series(1,90) g`)
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	since, until := day(60), day(12)
	read := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			clear(out)
			for _, filter := range []url.Values{{}, {"actor": {"po_1"}}, {"event_type": {"preview.ready"}}, {"event_type": {"machine"}}, {"resource_type": {"preview_lease"}}, {"outcome": {"unchanged"}},
				{"resource_type": {"machine_access"}, "resource_id": {audittest.Machine(2)}}, {"since": {since}, "until": {until}}, {"until": {until}, "actor": {"po_2"}}, {"actor": {"none"}}} {
				for after, page := "", 0; page == 0 || after != "" && page < 40; page++ {
					got, err := readAuditEvents(ctx, tx, filter.Encode(), after, 90)
					if err != nil {
						return err
					}
					raw, _ := json.Marshal(got)
					out[filter.Encode()+" after "+after] = string(raw)
					after = got.NextAfter
				}
			}
			for _, resource := range []string{"machine_access:" + audittest.Machine(1), "user:po_1", "user:none"} {
				for after, page := "", 0; page == 0 || after != ""; page++ {
					got, err := readAudit(ctx, tx, resource, after, 100)
					if err != nil {
						return err
					}
					raw, _ := json.Marshal(got)
					out[resource+" after "+after] = string(raw)
					after = got.NextAfter
				}
			}
			got, err := readAccountIPs(ctx, tx, "po_1")
			raw, _ := json.Marshal(got)
			out["addresses"] = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := read()
	audittest.PackAll(t, store)
	var rows, chunks int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM audit_events),(SELECT count(*) FROM audit_chunks)`).Scan(&rows, &chunks); err != nil || rows > 1500 || chunks < 5 {
		t.Fatalf("%d rows and %d chunks (%v): the events were not packed", rows, chunks, err)
	}
	got := read()
	if len(got) != len(want) {
		t.Fatalf("%d pages, want %d", len(got), len(want))
	}
	for name := range want {
		if got[name] != want[name] {
			t.Errorf("%s differs once packed:\n%.400s\nwant\n%.400s", name, got[name], want[name])
		}
	}
}
