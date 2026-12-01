package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// An older release's store (an extra table the current schema does not have) made hostd refuse to start. It is
// now set aside, one copy kept, and a fresh store opens.
func TestOpenResettingSetsAsideAnOldSchemaStore(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	first, err := Open(ctx, Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE input_decisions (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, Config{Root: root}); err == nil {
		t.Fatal("precondition: the old-schema store must fail plain Open")
	}
	if err := os.WriteFile(filepath.Join(root, resetPrefix+"20200101T000000Z"), []byte("older copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, reset, err := OpenResetting(ctx, Config{Root: root}, func() time.Time { return time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if reset != filepath.Join(root, resetPrefix+"20261201T070000Z") {
		t.Fatalf("reset = %q", reset)
	}
	entries, _ := os.ReadDir(root)
	kept := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), resetPrefix) && !strings.HasSuffix(entry.Name(), "-wal") && !strings.HasSuffix(entry.Name(), "-shm") {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("kept %d set-aside copies, want 1", kept)
	}
}

func TestOpenResettingLeavesAHealthyStoreAlone(t *testing.T) {
	root := t.TempDir()
	store, reset, err := OpenResetting(context.Background(), Config{Root: root}, nil)
	if err != nil || reset != "" {
		t.Fatalf("reset %q err %v", reset, err)
	}
	store.Close()
}
