package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpenReadOnlyMetadataPreservesExistingStore(t *testing.T) {
	ctx := context.Background()
	state, root := openStore(t, nil)
	defer state.Close()

	session := testSession()
	session.CommandPath = "/bin/sh"
	session.CommandArgs = []string{"-c", "echo private"}
	session.CommandEnv = []string{"PAPERBOAT_TEST_SECRET=private"}
	if err := state.CreateSession(ctx, session); err != nil {
		t.Fatal("create session:", err)
	}
	var argsBytes, envBytes int
	if err := state.db.QueryRowContext(ctx, `SELECT length(command_args),length(command_env) FROM sessions WHERE id=?`, session.ID).Scan(&argsBytes, &envBytes); err != nil {
		t.Fatal("read persisted command metadata lengths:", err)
	}
	if argsBytes == 0 || envBytes == 0 {
		t.Fatal("fixture did not persist command arguments and environment")
	}

	databasePath := filepath.Join(root, "state.db")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(databasePath, 0o640); err != nil {
			t.Fatal("set sentinel database mode:", err)
		}
	}
	beforeDatabase := readOnlyTestFile(t, databasePath)
	walPath := databasePath + "-wal"
	beforeWAL := readOnlyTestFile(t, walPath)
	if len(beforeWAL) == 0 {
		t.Fatal("fixture has no pending WAL frames to protect from checkpointing")
	}
	beforeMode, err := os.Stat(databasePath)
	if err != nil {
		t.Fatal("stat database:", err)
	}

	reader, err := OpenReadOnly(ctx, root)
	if err != nil {
		t.Fatal("open read-only store:", err)
	}
	metadata, _, err := reader.BoundedSessionMetadata(ctx, 1, readOnlyMetadataSize(session))
	if err != nil {
		t.Fatal("read bounded metadata:", err)
	}
	if len(metadata) != 1 || metadata[0].ID != session.ID || metadata[0].Name != session.Name || metadata[0].CWD != session.CWD {
		t.Fatal("read-only metadata did not return the persisted session")
	}
	if metadata[0].CommandPath != "" || len(metadata[0].CommandArgs) != 0 || len(metadata[0].CommandEnv) != 0 {
		t.Fatal("read-only metadata exposed command details")
	}
	if _, _, err := reader.BoundedSessionMetadata(ctx, 1, readOnlyMetadataSize(session)-1); !errors.Is(err, ErrResultTooLarge) {
		t.Fatalf("undersized metadata byte limit error = %v, want ErrResultTooLarge", err)
	}
	writeErr := reader.CreateSession(ctx, Session{
		ID: "ses_read_only_write", Name: "read-only-write", CWD: "/tmp",
		Columns: 80, Rows: 24, State: "running", Generation: 1,
	})
	if writeErr == nil {
		t.Fatal("read-only store accepted a session write")
	}
	metadata, _, err = reader.BoundedSessionMetadata(ctx, 1, readOnlyMetadataSize(session))
	if err != nil || len(metadata) != 1 || metadata[0].ID != session.ID {
		t.Fatal("failed write changed the original session state")
	}
	if err := reader.Close(); err != nil {
		t.Fatal("close read-only store:", err)
	}

	assertReadOnlyTestFileUnchanged(t, databasePath, beforeDatabase)
	assertReadOnlyTestFileUnchanged(t, walPath, beforeWAL)
	if runtime.GOOS != "windows" {
		afterMode, err := os.Stat(databasePath)
		if err != nil {
			t.Fatal("stat database after read:", err)
		}
		if beforeMode.Mode().Perm() != afterMode.Mode().Perm() {
			t.Fatalf("database permissions changed from %04o to %04o", beforeMode.Mode().Perm(), afterMode.Mode().Perm())
		}
	}
}

func TestOpenReadOnlyRejectsMissingAndInvalidStoresWithoutRepair(t *testing.T) {
	t.Run("missing database remains missing", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal("create store directory:", err)
		}
		if _, err := OpenReadOnly(context.Background(), root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing database error = %v, want os.ErrNotExist", err)
		}
		if _, err := os.Lstat(filepath.Join(root, "state.db")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("database after failed open error = %v, want os.ErrNotExist", err)
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != 0 {
			t.Fatalf("store directory entries after failed open = %d, err = %v", len(entries), err)
		}
	})

	t.Run("incompatible version is not migrated", func(t *testing.T) {
		state, root := openStore(t, nil)
		defer state.Close()
		if _, err := state.db.ExecContext(context.Background(), "PRAGMA user_version=2"); err != nil {
			t.Fatal("set incompatible version:", err)
		}
		if err := state.Close(); err != nil {
			t.Fatal("close fixture store:", err)
		}
		databasePath := filepath.Join(root, "state.db")
		before := readOnlyTestFile(t, databasePath)
		if _, err := OpenReadOnly(context.Background(), root); !errors.Is(err, ErrIncompatible) {
			t.Fatalf("incompatible database error = %v, want ErrIncompatible", err)
		}
		assertReadOnlyTestFileUnchanged(t, databasePath, before)
	})

	t.Run("schema drift is not repaired", func(t *testing.T) {
		state, root := openStore(t, nil)
		defer state.Close()
		if _, err := state.db.ExecContext(context.Background(), `CREATE TABLE unexpected_state(value TEXT)`); err != nil {
			t.Fatal("create schema drift:", err)
		}
		if err := state.Close(); err != nil {
			t.Fatal("close fixture store:", err)
		}
		databasePath := filepath.Join(root, "state.db")
		before := readOnlyTestFile(t, databasePath)
		if _, err := OpenReadOnly(context.Background(), root); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("invalid schema error = %v, want ErrCorrupt", err)
		}
		assertReadOnlyTestFileUnchanged(t, databasePath, before)
	})
}

// Closed sessions beyond a bound are left out, oldest first; they never make the history unreadable.
func TestBoundedSessionMetadataLeavesOutTheOldestClosed(t *testing.T) {
	ctx := context.Background()
	state, _ := openStore(t, nil)
	add := func(id, status string, exited int64) {
		record := testSession()
		record.ID, record.Name, record.State = id, "one name for all", status
		if exited != 0 {
			at := time.Unix(exited, 0)
			record.ExitedAt = &at
		}
		if err := state.CreateSession(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	add("old", "closed", 1)
	add("new", "closed", 3)
	add("mid", "exited", 2)
	add("run", "running", 0)
	read := func(maximum, maximumBytes int) (ids []string) {
		records, all, err := state.BoundedSessionMetadata(ctx, maximum, maximumBytes)
		if err != nil {
			t.Fatal(err)
		}
		if all != (maximumBytes == 1<<20) {
			t.Fatalf("%d records in %d bytes, all: %v", len(records), maximumBytes, all)
		}
		for _, record := range records {
			ids = append(ids, record.ID)
		}
		return ids
	}
	size := len("run") + len("one name for all") + len("/workspace")
	for _, got := range [][]string{read(3, 1<<20), read(100, 3*size)} {
		if !slices.Equal(got, []string{"mid", "new", "run"}) {
			t.Fatalf("kept %v", got)
		}
	}
	add("run2", "running", 0)
	if _, _, err := state.BoundedSessionMetadata(ctx, 1, 1<<20); !errors.Is(err, ErrResultTooLarge) {
		t.Fatalf("two running sessions in room for one: %v", err)
	}
}

// The stores of earlier versions keep one session per name; this version still reads them.
func TestAStoreWithUniqueSessionNamesStillOpens(t *testing.T) {
	ctx := context.Background()
	state, root := openStore(t, nil)
	var table string
	if err := state.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='sessions'`).Scan(&table); err != nil {
		t.Fatal(err)
	}
	unique := strings.Replace(table, "name TEXT NOT NULL,", "name TEXT NOT NULL UNIQUE,", 1)
	if unique == table {
		t.Fatalf("no plain name column in %s", table)
	}
	for _, statement := range []string{"PRAGMA foreign_keys=OFF", "DROP TABLE sessions", unique} {
		if _, err := state.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	earlier, err := OpenReadOnly(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	earlier.Close()
}

func TestBoundedSessionMetadataRejectsOversizeBeforeScanning(t *testing.T) {
	testCases := []struct {
		name         string
		maximum      int
		maximumBytes int
		addSecondRow bool
	}{
		{name: "count", maximum: 1, maximumBytes: 1024, addSecondRow: true},
		{name: "bytes", maximum: 1, maximumBytes: 1},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := context.Background()
			state, root := openStore(t, nil)
			defer state.Close()
			first := testSession()
			if err := state.CreateSession(ctx, first); err != nil {
				t.Fatal("create first session:", err)
			}
			if testCase.addSecondRow {
				second := testSession()
				second.ID, second.Name = "ses_2", "second"
				if err := state.CreateSession(ctx, second); err != nil {
					t.Fatal("create second session:", err)
				}
			}
			// Generation zero is valid SQLite state but invalid session metadata.
			// The applicable size bound must win before records are scanned.
			invalidID := first.ID
			if testCase.addSecondRow {
				invalidID = "ses_2"
			}
			if _, err := state.db.ExecContext(ctx, `UPDATE sessions SET generation=0 WHERE id=?`, invalidID); err != nil {
				t.Fatal("make metadata row invalid:", err)
			}
			reader, err := OpenReadOnly(ctx, root)
			if err != nil {
				t.Fatal("open read-only store:", err)
			}
			defer reader.Close()
			if _, _, err := reader.BoundedSessionMetadata(ctx, testCase.maximum, testCase.maximumBytes); !errors.Is(err, ErrResultTooLarge) {
				t.Fatalf("bounded metadata error = %v, want ErrResultTooLarge", err)
			}
		})
	}
}

func readOnlyMetadataSize(session Session) int {
	return len(session.ID) + len(session.Name) + len(session.CWD) + len(session.ExitSignal)
}

func readOnlyTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read store file:", err)
	}
	return data
}

func assertReadOnlyTestFileUnchanged(t *testing.T, path string, before []byte) {
	t.Helper()
	after := readOnlyTestFile(t, path)
	if !bytes.Equal(before, after) {
		t.Fatal("read-only store changed a database file")
	}
}

// The store of an ended version is deleted from as it is, whatever its version, and the output goes with the terminal.
func TestDeleteStoppedSessionKeepsTheStoresVersion(t *testing.T) {
	state, root := openStore(t, nil)
	record := testSession()
	if err := state.CreateSession(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	if _, _, err := state.AppendOutput(t.Context(), record.ID, 1, 0, []byte("private"), 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := state.db.ExecContext(t.Context(), fmt.Sprintf("PRAGMA user_version=%d", CurrentVersion+1)); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		if found, err := DeleteStoppedSession(t.Context(), root, record.ID); err != nil || found != want {
			t.Fatalf("delete: found %t, %v; want %t", found, err, want)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, output int
	if err := errors.Join(db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version), db.QueryRowContext(t.Context(), "SELECT count(*) FROM output_events").Scan(&output)); err != nil {
		t.Fatal(err)
	}
	if version != CurrentVersion+1 || output != 0 {
		t.Fatalf("version %d with %d pieces of output; want %d and none", version, output, CurrentVersion+1)
	}
	if found, err := DeleteStoppedSession(t.Context(), t.TempDir(), record.ID); found || err != nil {
		t.Fatalf("delete without a store: found %t, %v", found, err)
	}
}
