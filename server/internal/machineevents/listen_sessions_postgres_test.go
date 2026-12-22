package machineevents

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Every LISTEN session used to take a new connection and wake every held wait when it started: each of N idle machines
// re-read its generations every 24 s, all at the same moment, and each edge's endpoint wait was answered with nothing
// changed. The connection now lives across sessions: a session boundary wakes nobody and loses nothing.
func TestListenSessionBoundaryWakesNobodyOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	hub := NewHub(database.Pool(), database.Direct())
	watch := hub.Watch("session-boundary")
	defer watch.Close()
	session := func() {
		t.Helper()
		if err := hub.ListenFor(ctx, 200*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	woken := func(within time.Duration) bool {
		t.Helper()
		woken, err := watch.Wait(ctx, within)
		if err != nil {
			t.Fatal(err)
		}
		return woken
	}
	notify := func() {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, `SELECT pg_notify('machine_events','session-boundary')`); err != nil {
			t.Fatal(err)
		}
	}
	session()
	if !woken(time.Second) {
		t.Fatal("the first session must wake the waiters: what was published before LISTEN is not notified")
	}
	session()
	if woken(10 * time.Millisecond) {
		t.Fatal("a session on the kept connection woke a waiter although nothing was published")
	}
	notify() // between two sessions: it queues on the kept connection
	session()
	if !woken(time.Second) {
		t.Fatal("a notification sent between two sessions was lost")
	}
	// A connection that broke between sessions wakes the waiters, and the next session listens again.
	if err := hub.listenConn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	session()
	if !woken(time.Second) {
		t.Fatal("a broken LISTEN connection must wake the waiters")
	}
	session()
	watch.Wait(ctx, 10*time.Millisecond) // the reconnect's own wake
	notify()
	session()
	if !woken(time.Second) {
		t.Fatal("the listener did not come back after its connection broke")
	}
}
