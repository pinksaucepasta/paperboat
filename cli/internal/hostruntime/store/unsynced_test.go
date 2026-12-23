package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestUnsyncedRestoresFullSync(t *testing.T) {
	state, err := Open(context.Background(), Config{Root: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	mode := func() (value int) {
		if err := state.db.QueryRow("PRAGMA synchronous").Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	ctx, cancel := context.WithCancel(context.Background())
	failed := errors.New("failed")
	if err := state.Unsynced(ctx, func() error {
		if mode() != 1 {
			t.Error("work runs with a sync per commit")
		}
		cancel()
		return failed
	}); err != failed {
		t.Fatal("the work's error was dropped")
	}
	if mode() != 2 {
		t.Fatal("later commits are not synced")
	}
}

// Terminal output is not flushed to the disk; every other write still is.
func TestOutputIsWrittenUnsyncedAndLeavesLaterCommitsSynced(t *testing.T) {
	ctx := context.Background()
	var state *Store
	var during []int
	hook := func(string) error { return nil }
	state, err := Open(ctx, Config{Root: filepath.Join(t.TempDir(), "state"), FailureHook: func(step string) error { return hook(step) }})
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err := state.CreateSession(ctx, Session{ID: "session_1", Name: "one", CWD: "/", CommandPath: "/bin/sh", Columns: 80, Rows: 24, State: "running", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	conn, err := state.unsyncedConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mode := func(row interface{ Scan(...any) error }) {
		var value int
		if err := row.Scan(&value); err != nil {
			t.Fatal(err)
		}
		during = append(during, value)
	}
	mode(conn.QueryRowContext(ctx, "PRAGMA synchronous"))
	conn.release()
	for _, fail := range []error{nil, errors.New("failed")} {
		hook = func(step string) error {
			if step == "append_before_commit" {
				return fail
			}
			return nil
		}
		start := uint64(0)
		if fail != nil {
			start = 5
		}
		if _, _, err := state.AppendOutput(ctx, "session_1", 1, start, []byte("hello"), 1<<20); (err != nil) != (fail != nil) {
			t.Fatal(err)
		}
		mode(state.db.QueryRowContext(ctx, "PRAGMA synchronous"))
	}
	if len(during) != 3 || during[0] != 1 || during[1] != 2 || during[2] != 2 {
		t.Fatalf("synchronous was %v, want 1 (output), then 2 (everything else)", during)
	}
}
