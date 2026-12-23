package audit

import (
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A column of audit_events that a chunk does not name would be lost when its events are packed.
func TestChunksHoldEveryColumnOnPostgres(t *testing.T) {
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
	defer store.Close()
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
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
