package maintenance

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func openStore(t *testing.T) *db.DB {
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
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.maintenance`); err != nil {
		t.Fatal(err)
	}
	return store
}

func until(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within %s: %s", limit, what)
		}
	}
}

func on(s *State) bool { _, is := s.On(); return is }

// A notification that comes while one session ends and the next begins is heard too, for the switch's listeners and for Also.
func TestNothingIsLostBetweenSessions(t *testing.T) {
	store := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	var heard atomic.Int64
	s := New(store, "", quiet)
	s.Also("paperboat_test_also", func() { heard.Add(1) })
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for ctx.Err() == nil {
			_ = s.ListenFor(ctx, 200*time.Millisecond)
		}
	}()
	defer func() { cancel(); <-ended }()
	until(t, 5*time.Second, "a new connection calls the listener", func() bool { return heard.Load() >= 1 })
	for range 50 {
		if _, err := store.Pool().Exec(ctx, `SELECT pg_notify('paperboat_test_also','')`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	until(t, 5*time.Second, "all 50 are heard", func() bool { return heard.Load() >= 51 })
}

// Every server follows the switch within a second, says what the operator wrote, counts in the panel, and serves again.
func TestEveryServerFollowsTheSwitch(t *testing.T) {
	store := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const operator = "opr_0123456789abcdef0123456789abcdef"
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,'maintenance@example.test','x') ON CONFLICT DO NOTHING`, operator); err != nil {
		t.Fatal(err)
	}
	var servers []*State
	for _, id := range []string{"maintenance-a", "maintenance-b"} {
		s := New(store, "", quiet)
		servers = append(servers, s)
		go func() {
			for ctx.Err() == nil {
				_ = s.ListenFor(ctx, 10*time.Second)
			}
		}()
		// The row server/ee keeps for each of several servers, with what this one says about maintenance.
		go func() {
			for ctx.Err() == nil {
				changed := s.Changed()
				_, _ = store.Pool().Exec(ctx, `INSERT INTO paperboat.control_server_nodes(id,region,state,version,commit,started_at,maintenance,last_seen_at)
 VALUES($1,'mumbai','active','test','test',now(),$2,now()) ON CONFLICT (id) DO UPDATE SET maintenance=excluded.maintenance,last_seen_at=now()`, id, s.Mark())
				select {
				case <-ctx.Done():
				case <-changed:
				}
			}
		}()
	}
	t.Cleanup(func() {
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.control_server_nodes WHERE id LIKE 'maintenance-%'`)
	})
	counted := func(want int) func() bool {
		return func() bool {
			status, err := servers[0].Status(ctx)
			return err == nil && status.Servers == 2 && status.ServersOn == want
		}
	}
	until(t, 5*time.Second, "both servers are listed", counted(0))
	held, release := servers[1].Serving(ctx)
	defer release()

	end := time.Now().Add(time.Hour).Truncate(time.Second)
	status, err := servers[0].Set(ctx, operator, Input{On: true, Text: "New  disks.\n", ExpectedEnd: &end})
	if err != nil {
		t.Fatal(err)
	}
	if !on(servers[0]) || !status.On || status.Text != "New disks." || status.By != "maintenance@example.test" || !status.ExpectedEnd.Equal(end) {
		t.Fatalf("status after switching on = %+v", status)
	}
	until(t, time.Second, "the other server heard it", func() bool { return on(servers[1]) })
	until(t, time.Second, "a held request ended", func() bool { return held.Err() != nil })
	until(t, 2*time.Second, "both servers count as on", counted(2))
	if notice, _ := servers[1].On(); notice.Text != "New disks." || !notice.ExpectedEnd.Equal(end) {
		t.Fatalf("notice = %+v", notice)
	}
	// Another text keeps since and who.
	changed, err := servers[1].Set(ctx, operator, Input{On: true, Text: "Longer."})
	if err != nil || !changed.Since.Equal(*status.Since) || changed.Text != "Longer." || changed.ExpectedEnd != nil {
		t.Fatalf("changed = %+v, %v", changed, err)
	}
	if status, err = servers[0].Set(ctx, operator, Input{}); err != nil || status.On {
		t.Fatalf("switching off = %+v, %v", status, err)
	}
	until(t, time.Second, "the other server serves again", func() bool { return !on(servers[1]) })
	until(t, 2*time.Second, "no server counts as on", counted(0))
	if !servers[1].Settling() {
		t.Fatal("computers would be marked as gone right after the end")
	}
	var events []string
	rows, err := store.Pool().Query(ctx, `SELECT event_type FROM paperboat.audit_events WHERE resource_type='maintenance' AND actor_user_id=$1 ORDER BY cursor_sequence`, operator)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var event string
		if err = rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if want := []string{"maintenance.started", "maintenance.changed", "maintenance.ended"}; !slices.Equal(events, want) {
		t.Fatalf("audited %v, want %v", events, want)
	}
	past := time.Now().Add(-time.Minute)
	for _, bad := range []Input{{On: true, Text: strings.Repeat("x", 501)}, {On: true, ExpectedEnd: &past}} {
		if _, err = servers[0].Set(ctx, operator, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Set(%+v) = %v", bad, err)
		}
	}
}

// A server that starts while it is on refuses from its first request.
func TestARestartKeepsMaintenance(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()
	if err := Set(ctx, store, "", "host-1", Input{On: true}); err != nil {
		t.Fatal(err)
	}
	s := New(store, "", quiet)
	if err := s.Refresh(ctx); err != nil || !on(s) || s.Mark() != "switch" {
		t.Fatalf("after a start: on %t, %v", on(s), err)
	}
	if status, err := s.Status(ctx); err != nil || status.By != "host-1" || status.Servers != 1 || status.ServersOn != 1 {
		t.Fatalf("status of a server alone = %+v, %v", status, err)
	}
}

// A machine's own file works without the database, holds against the switch, and its end is stored once the database is back.
func TestTheFileWorksWithoutTheDatabase(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	gone, err := db.Open(config.Database{Driver: "postgres", DSN: "postgres://nobody@127.0.0.1:1/lane_test?sslmode=disable&connect_timeout=1"})
	if err != nil {
		t.Fatal(err)
	}
	defer gone.Close()
	s := New(gone, dir, quiet)
	if err = s.Refresh(ctx); err == nil || on(s) {
		t.Fatalf("without file and database: on %t, %v", on(s), err)
	}
	if err = WriteFile(dir, File{Notice: shared.Notice{Text: "The database is being restored."}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err = s.Refresh(ctx); err == nil || !on(s) || s.Mark() != "file" {
		t.Fatalf("with the file: on %t, mark %q, %v", on(s), s.Mark(), err)
	}
	if notice, _ := s.On(); notice.Text != "The database is being restored." {
		t.Fatalf("notice = %+v", notice)
	}
	s.db = store // it answers again
	if err = Set(ctx, store, "", "host-1", Input{}); err != nil {
		t.Fatal(err)
	}
	if err = s.Refresh(ctx); err != nil || !on(s) {
		t.Fatalf("the switch ended the machine's own maintenance: %v", err)
	}
	if removed, err := RemoveFile(dir); err != nil || !removed {
		t.Fatalf("remove = %t, %v", removed, err)
	}
	// The row still names the end of a maintenance long ago.
	if _, err = store.Pool().Exec(ctx, `UPDATE paperboat.maintenance SET ended_at=now()-interval '30 days'`); err != nil {
		t.Fatal(err)
	}
	if err = s.Refresh(ctx); err != nil || on(s) {
		t.Fatalf("without the file: on %t, %v", on(s), err)
	}
	if !s.Settling() {
		t.Fatal("computers would be marked as gone right after the end of a file's maintenance")
	}
	// Another server, and the worker that fetches missed payments, know it from the database.
	other := New(store, "", quiet)
	if err = other.Refresh(ctx); err != nil || !other.Settling() {
		t.Fatalf("the end of a file's maintenance is not known elsewhere: %v", err)
	}
	fetched := 0
	fetch := func(context.Context) error { fetched++; return nil }
	failed := errors.New("no answer")
	if err = CatchUpPayments(ctx, store, func(context.Context) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("a failed catch-up = %v", err)
	}
	for range 2 {
		if err = CatchUpPayments(ctx, store, fetch); err != nil {
			t.Fatal(err)
		}
	}
	if fetched != 1 {
		t.Fatalf("missed payments fetched %d times, want once", fetched)
	}
	// A file nobody can read still means maintenance.
	if err = os.WriteFile(dir+"/"+fileName, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = s.Refresh(ctx); err != nil || !on(s) {
		t.Fatalf("with a broken file: on %t, %v", on(s), err)
	}
}

// The file is put back before the database heard of its end: that end is not stored as one.
func TestAFilePutBackHasNotEnded(t *testing.T) {
	s := New(nil, "", quiet)
	for _, file := range []*File{{}, nil, {}} {
		s.apply(nil, file, true)
	}
	if s.fileEnded || !on(s) {
		t.Fatalf("ended %t, on %t", s.fileEnded, on(s))
	}
}

// Work stops while maintenance is on, comes back afterwards, and what marks things as gone waits longer.
func TestHoldStopsWork(t *testing.T) {
	s := New(nil, "", quiet)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type probe struct{ started, stopped, held chan bool }
	start := func(work Work) probe {
		p := probe{make(chan bool, 8), make(chan bool, 8), make(chan bool, 8)}
		run := s.Hold(work, func(ctx context.Context) error {
			p.started <- true
			<-ctx.Done()
			p.stopped <- true
			return ctx.Err()
		}, func(held bool) { p.held <- held })
		go func() { _ = run(ctx) }()
		return p
	}
	happens := func(what string, c chan bool, want bool) {
		t.Helper()
		select {
		case got := <-c:
			if got != want {
				t.Fatalf("%s: got %t", what, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not happen", what)
		}
	}
	stops, settles, runs := start(Stops), start(Settles), start(Runs)
	for _, p := range []probe{stops, settles, runs} {
		happens("start", p.started, true)
	}
	s.apply(&row{on: true}, nil, false)
	for _, p := range []probe{stops, settles} {
		happens("stop", p.stopped, true)
		happens("held", p.held, true)
	}
	s.apply(&row{}, nil, false)
	happens("released", stops.held, false)
	happens("start again", stops.started, true)
	select {
	case <-settles.started:
		t.Fatal("work that marks things as gone started right after the end")
	case <-runs.stopped:
		t.Fatal("work that must go on was stopped")
	case <-time.After(100 * time.Millisecond):
	}
	long := SettleAfter + time.Second
	s.apply(&row{endedAgo: &long}, nil, false)
	s.apply(&row{on: true}, nil, false) // wakes it; the next end lies in the past
	s.apply(&row{endedAgo: &long}, nil, false)
	s.mu.Lock()
	s.endedAt = time.Now().Add(-long)
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	happens("released", settles.held, false)
	happens("start again", settles.started, true)
}
