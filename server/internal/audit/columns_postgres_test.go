package audit

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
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
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

// The database's own functions write events too; the catalog names every one of them.
func TestDatabaseFunctionsWriteKnownEvents(t *testing.T) {
	rows, err := openTestDB(t).SQL().QueryContext(t.Context(), `SELECT p.proname, p.prosrc FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='paperboat' AND p.prosrc ILIKE '%insert into%audit_events%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		var name, source string
		if err := rows.Scan(&name, &source); err != nil {
			t.Fatal(err)
		}
		for _, insert := range sqlAuditInsert.FindAllString(source, -1) {
			for _, m := range sqlEventType.FindAllStringSubmatch(insert, -1) {
				if found++; !Known(m[1]) {
					t.Errorf("function %s writes %s, which catalog.go does not name", name, m[1])
				}
			}
		}
	}
	if err := rows.Err(); err != nil || found == 0 {
		t.Fatalf("%d events found in functions (%v)", found, err)
	}
}

// A column of audit_events that a chunk does not name would be lost when its events are packed.
func TestChunksHoldEveryColumnOnPostgres(t *testing.T) {
	store := openTestDB(t)
	known := map[string]bool{"cursor_sequence": true, "created_at": true}
	for _, c := range allColumns {
		known[c.name] = true
	}
	rows, err := store.SQL().QueryContext(t.Context(), `SELECT column_name FROM information_schema.columns WHERE table_schema='paperboat' AND table_name='audit_events'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if n++; !known[name] {
			t.Errorf("audit_events.%s is not in headColumns or tailColumns", name)
		}
	}
	if err := rows.Err(); err != nil || n != len(known) {
		t.Fatalf("audit_events has %d columns, chunks hold %d (%v)", n, len(known), err)
	}
}
