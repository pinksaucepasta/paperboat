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
	if _, err := openOnce(ctx, Config{Root: root}); err == nil {
		t.Fatal("precondition: the old-schema store must fail to open as it is")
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

// Every production caller uses Open, and Open itself resets: hostd's process owner once used a non-resetting open
// and kept failing on a 2026.11.19 store. Runs on Linux, macOS and Windows (the store is shared code).
func TestPlainOpenResetsAnOldSchemaStore(t *testing.T) {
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
	reported := ""
	previous := ResetReporter
	ResetReporter = func(_ context.Context, setAside string) { reported = setAside }
	t.Cleanup(func() { ResetReporter = previous })
	store, err := Open(ctx, Config{Root: root})
	if err != nil {
		t.Fatalf("plain Open did not reset: %v", err)
	}
	defer store.Close()
	if !strings.HasPrefix(filepath.Base(reported), resetPrefix) {
		t.Fatalf("reset not reported: %q", reported)
	}
}

// No production code outside this package opens the runtime state database itself, so nothing can bypass Open's
// reset.
func TestNoProductionCodeOpensTheStateDatabaseDirectly(t *testing.T) {
	cli, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	self, _ := filepath.Abs(".")
	err = filepath.WalkDir(cli, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path == self || entry.Name() == "testdata" || entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(body)
		if strings.Contains(text, `"state.db"`) && strings.Contains(text, `sql.Open(`) {
			t.Errorf("%s opens state.db with sql.Open; use store.Open so an invalid store is reset", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
