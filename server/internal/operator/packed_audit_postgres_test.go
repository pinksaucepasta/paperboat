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

// The operator's audit log under every filter and an account's addresses say the same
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
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES('po_1','po_1','po_1@example.test','Maya','active'),('po_2','po_2','po_2@example.test','','active') ON CONFLICT DO NOTHING`)
	audittest.Log{Workspaces: []string{"team:a", "team:b", "personal:po_1", ""}, Accounts: []string{"po_1", "po_2"}, Events: 1500, Days: 100}.Seed(t, store)
	// The request that wrote an event is in its metadata, or in its own column.
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at,request_id,metadata)
 SELECT 'login_'||g,'po_1','user',(ARRAY['user.signed_in','cli.approved'])[1+g%2],'user','po_1','198.51.100.'||g%30,now()-g*interval '1 day',
 CASE WHEN g%2=1 THEN 'request_'||g END,CASE WHEN g%2=0 THEN jsonb_build_object('request_id','request_'||g) ELSE '{}'::jsonb END FROM generate_series(1,90) g`)
	day := func(n int) string {
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	since, until := day(60), day(12)
	read := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			clear(out)
			for _, filter := range []url.Values{{}, {"by": {"staff"}}, {"by": {"staff"}, "about": {audittest.Machine(2)}}, {"actor": {"po_1"}}, {"actor": {"PO_2@example.test"}}, {"actor": {audittest.Token(1)}},
				{"action": {"tunnel.started"}}, {"action": {"machine,tunnel.paused"}}, {"about": {audittest.Machine(2)}}, {"about": {"po_1"}, "result": {"denied"}},
				{"about": {"request_7"}}, {"about": {"request_60"}}, {"about": {"tunnel.started"}},
				{"since": {since}, "until": {until}}, {"until": {until}, "actor": {"po_2"}}, {"actor": {"none"}}} {
				for after, page := "", 0; page == 0 || after != "" && page < 40; page++ {
					got, err := readAudit(ctx, tx, filter.Encode(), after, 90)
					if err != nil {
						return err
					}
					if page == 0 && filter.Get("actor") != "none" && len(got.Events) == 0 {
						t.Fatalf("%s finds nothing", filter.Encode())
					}
					raw, _ := json.Marshal(got)
					out[filter.Encode()+" after "+after] = string(raw)
					after = got.NextAfter
				}
			}
			named, err := readAudit(ctx, tx, "action=user.signed_in&about=maya", "", 1)
			if err != nil {
				return err
			}
			if len(named.Events) != 1 || named.Events[0].Actor.DisplayName != "Maya" || named.Events[0].Target.DisplayName != "Maya" || named.Events[0].Target.Name != "po_1@example.test" {
				t.Fatalf("a person is not found and shown by name: %+v", named.Events)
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
