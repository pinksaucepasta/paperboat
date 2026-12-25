package database

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// failingMachine is a computer in a folder whose failAt-th step goes wrong in one of these ways.
type failingMachine struct {
	live      string
	up        bool
	step      int
	failAt    int
	how       string
	interrupt context.CancelFunc // ends the restore's context, as a signal does
	noBackup  bool               // the backup place has nothing to restore
	archive   [2]bool            // on in the settings, on in the running server
	answers   map[string]string
	did       []string
}

const (
	refuses  = "refuses" // the step does nothing and fails
	lies     = "does it and says it failed"
	signal   = "a signal before" // the context ends before the step
	signal2  = "a signal after"  // the context ends after the step
	crashes  = "a crash before"  // pbh is gone, before the step
	crashes2 = "a crash after"   // or after it
)

type crash struct{}

var errInjected = errors.New("injected")

func (m *failingMachine) do(ctx context.Context, name string, act func() error) error {
	m.step++
	now := m.step == m.failAt
	m.did = append(m.did, name)
	if now {
		switch m.how {
		case refuses:
			return errInjected
		case signal:
			m.interrupt()
		case crashes:
			panic(crash{})
		}
	}
	if err := ctx.Err(); err != nil { // no program starts under an ended context
		return err
	}
	err := act()
	if now {
		switch m.how {
		case lies:
			return errInjected
		case signal2:
			m.interrupt()
		case crashes2:
			panic(crash{})
		}
	}
	return err
}

func (m *failingMachine) running(ctx context.Context) (up bool, err error) {
	err = m.do(ctx, "running", func() error { up = m.up; return nil })
	return up, err
}

func (m *failingMachine) start(ctx context.Context) error {
	return m.do(ctx, "start", func() error {
		if m.up {
			return errors.New("already running")
		}
		if !complete(m.live) {
			return errors.New("no database to start")
		}
		m.up, m.archive[1] = true, m.archive[0]
		return nil
	})
}

func (m *failingMachine) stop(ctx context.Context, now bool) error {
	return m.do(ctx, "stop", func() error { m.up = false; return nil })
}

func (m *failingMachine) query(ctx context.Context, database, sql string) (answer string, err error) {
	err = m.do(ctx, "query", func() error {
		if !m.up {
			return errors.New("no server")
		}
		for part, text := range m.answers {
			if strings.Contains(sql, part) {
				answer = text
				return nil
			}
		}
		switch {
		case strings.Contains(sql, "pg_is_in_recovery"):
			answer = "f"
		case strings.Contains(sql, "json_build_object"):
			answer = `{"tables":3,"migration":930,"users":2}`
		case strings.Contains(sql, "from pg_database"):
			answer = "paperboat\npostgres\ntemplate1"
		case strings.Contains(sql, "count(*)"):
			answer = "0"
		case strings.Contains(sql, "archive_mode = on"):
			m.archive[0] = true
		}
		return nil
	})
	return answer, err
}

func (m *failingMachine) backRest(ctx context.Context, out io.Writer, limit time.Duration, args ...string) error {
	return m.do(ctx, "pgbackrest "+args[len(args)-1], func() error {
		if args[len(args)-1] != "restore" {
			return nil
		}
		if m.noBackup {
			return errors.New("no backup set found")
		}
		m.archive[0] = false
		return makeDatabase(m.live, "restored")
	})
}

func (m *failingMachine) makeData(path string) error {
	return m.do(context.Background(), "make data", func() error { return os.MkdirAll(path, 0o700) })
}

func (m *failingMachine) rename(from, to string) error {
	return m.do(context.Background(), "rename to "+filepath.Ext(to), func() error {
		if m.up && from == m.live {
			panic("moved a running database")
		}
		return os.Rename(from, to)
	})
}

func (m *failingMachine) remove(path string) error {
	return m.do(context.Background(), "remove "+filepath.Base(path), func() error { return os.RemoveAll(path) })
}

func (m *failingMachine) mountPoint(string) (bool, error) { return false, nil }
func (m *failingMachine) space(string) (uint64, uint64, error) {
	return 1 << 30, 100 << 30, nil
}

func makeDatabase(dir, content string) error {
	err := errors.Join(os.MkdirAll(filepath.Join(dir, "global"), 0o700), os.MkdirAll(filepath.Join(dir, "pg_wal"), 0o700))
	for name, text := range map[string]string{"PG_VERSION": "17\n", "global/pg_control": content, "postgresql.auto.conf": "", "pg_wal/00000002.history": "1\n"} {
		err = errors.Join(err, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	return err
}

// holds is what the database at path is: original, restored, or nothing complete.
func holds(path string) string {
	if !complete(path) {
		return ""
	}
	data, _ := os.ReadFile(filepath.Join(path, "global/pg_control"))
	return string(data)
}

func newTestRestorer(t *testing.T) (*restorer, *failingMachine) {
	t.Helper()
	dir := t.TempDir()
	m := &failingMachine{live: filepath.Join(dir, "data"), up: true, archive: [2]bool{true, true}, interrupt: func() {}}
	if err := makeDatabase(m.live, "original"); err != nil {
		t.Fatal(err)
	}
	return &restorer{on: m, live: m.live, lock: filepath.Join(dir, "lock"), log: filepath.Join(dir, "log"), out: io.Discard, pause: time.Millisecond}, m
}

// attempt runs one part of a restore, which a crash may cut off.
func attempt(m *failingMachine, part func(context.Context) error) (crashed bool, err error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.interrupt = cancel
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crash); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	return false, part(ctx)
}

// atEveryStep runs test with a machine that fails at its first step, at its second, and so on, in every way, until the part under test
// ends before the failure. setup may bring the machine to where the part starts.
func atEveryStep(t *testing.T, setup func(*testing.T, *restorer, *failingMachine), part func(*restorer, context.Context) error,
	check func(t *testing.T, r *restorer, m *failingMachine, err error, crashed bool)) {
	t.Helper()
	for _, how := range []string{refuses, lies, signal, signal2, crashes, crashes2} {
		for n := 1; ; n++ {
			if n > 200 {
				t.Fatal("the restore does not end")
			}
			r, m := newTestRestorer(t)
			setup(t, r, m)
			m.did, m.failAt, m.how = nil, m.step+n, how
			crashed, err := attempt(m, func(ctx context.Context) error { return part(r, ctx) })
			reached := m.step >= m.failAt
			m.failAt = 0
			where := fmt.Sprintf("%s at step %d", how, n)
			if reached {
				where += " (" + m.did[n-1] + ")"
			}
			t.Run(where, func(t *testing.T) {
				if !reached && (err != nil || crashed) {
					t.Fatalf("without a failure: %v", err)
				}
				check(t, r, m, err, crashed)
			})
			if !reached {
				break
			}
		}
	}
}

func (r *restorer) original(t *testing.T) {
	t.Helper()
	if holds(r.live) != "original" && holds(r.aside()) != "original" {
		t.Fatalf("THE DATABASE IS LOST: in its place is %q, aside %q", holds(r.live), holds(r.aside()))
	}
}

// returned: everything is as before the restore.
func (r *restorer) returned(t *testing.T, m *failingMachine) {
	t.Helper()
	if holds(r.live) != "original" || !m.up || exists(r.aside()) || exists(filepath.Join(r.live, wasEmpty)) {
		t.Fatalf("not as before: in its place is %q, running %t, aside %t", holds(r.live), m.up, exists(r.aside()))
	}
}

// giveUp is what a person does after a restore went wrong: undo, and a start of the database if pbh was gone before its own.
func (r *restorer) giveUp(t *testing.T, m *failingMachine) {
	t.Helper()
	_, err := attempt(m, r.undo)
	if exists(r.aside()) || err != nil && !errors.Is(err, ErrNoUnfinishedRestore) {
		t.Fatalf("undo: %v", err)
	}
	if !m.up {
		if err := m.start(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	r.returned(t, m)
}

func nothing(*testing.T, *restorer, *failingMachine) {}

func TestARestoreThatFailsAnywhereReturnsToTheDatabase(t *testing.T) {
	for _, ontoEmpty := range []bool{false, true} {
		atEveryStep(t, nothing, func(r *restorer, ctx context.Context) error { return r.begin(ctx, ontoEmpty, time.Time{}) },
			func(t *testing.T, r *restorer, m *failingMachine, err error, crashed bool) {
				r.original(t)
				if err == nil && !crashed {
					if holds(r.live) != "restored" || holds(r.aside()) != "original" || m.archive[1] || exists(filepath.Join(r.aside(), wasEmpty)) != ontoEmpty {
						t.Fatalf("a restore that worked: %q, aside %q, archiving %t", holds(r.live), holds(r.aside()), m.archive[1])
					}
				}
				if err != nil {
					r.returned(t, m)
				}
				r.giveUp(t, m)
			})
	}
}

// The backup cannot be restored, and then the way back fails as well.
func TestAReturnThatFailsAnywhereCanBeRunAgain(t *testing.T) {
	atEveryStep(t, func(t *testing.T, r *restorer, m *failingMachine) { m.noBackup = true },
		func(r *restorer, ctx context.Context) error {
			if err := r.begin(ctx, false, time.Time{}); err == nil {
				return errors.New("restored without a backup")
			}
			return nil
		},
		func(t *testing.T, r *restorer, m *failingMachine, err error, crashed bool) {
			r.original(t)
			r.giveUp(t, m)
		})
	atEveryStep(t, begun(false), func(r *restorer, ctx context.Context) error { return r.undo(ctx) },
		func(t *testing.T, r *restorer, m *failingMachine, err error, crashed bool) {
			r.original(t)
			r.giveUp(t, m)
			if exists(r.givenUp()) && err == nil && !crashed {
				t.Fatal("the copy that was given up stayed")
			}
		})
}

func begun(ontoEmpty bool) func(*testing.T, *restorer, *failingMachine) {
	return func(t *testing.T, r *restorer, m *failingMachine) {
		t.Helper()
		if err := r.begin(context.Background(), ontoEmpty, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnAcceptThatFailsAnywhereCanBeRunAgain(t *testing.T) {
	for _, ontoEmpty := range []bool{false, true} {
		atEveryStep(t, begun(ontoEmpty), func(r *restorer, ctx context.Context) error { return r.accept(ctx) },
			func(t *testing.T, r *restorer, m *failingMachine, err error, crashed bool) {
				if err != nil || crashed {
					finished := !exists(r.aside()) && !exists(r.accepting())
					if again := r.accept(context.Background()); again != nil && !(finished && errors.Is(again, ErrNoUnfinishedRestore)) {
						t.Fatalf("accept again: %v", again)
					}
				}
				replaced, _ := filepath.Glob(r.live + ".replaced-*")
				if holds(r.live) != "restored" || !m.up || !m.archive[1] || exists(r.aside()) || exists(r.accepting()) {
					t.Fatalf("in its place is %q, running %t, archiving %t", holds(r.live), m.up, m.archive[1])
				}
				if !strings.Contains(strings.Join(m.did, ","), "00000002.history") {
					t.Fatal("the history was not sent")
				}
				if ontoEmpty && len(replaced) != 0 || !ontoEmpty && (len(replaced) != 1 || holds(replaced[0]) != "original") {
					t.Fatalf("kept: %v", replaced)
				}
			})
	}
}

func TestARestoreIsRefusedBeforeAnythingChanges(t *testing.T) {
	for name, c := range map[string]struct {
		ontoEmpty bool
		answers   map[string]string
		setup     func(*testing.T, *restorer)
		want      error
	}{
		"in use":                 {false, map[string]string{"pg_stat_activity": "2"}, nil, ErrDatabaseInUse},
		"not empty":              {true, map[string]string{"pg_class": "7"}, nil, ErrDatabaseNotEmpty},
		"another database":       {true, map[string]string{"from pg_database": "other\npaperboat"}, nil, ErrDatabaseNotEmpty},
		"unfinished":             {false, nil, func(t *testing.T, r *restorer) { _ = os.Mkdir(r.aside(), 0o700) }, ErrRestoreUnfinished},
		"another one is running": {false, nil, func(t *testing.T, r *restorer) { t.Cleanup(must[func()](t)(lockFile(r.lock, false))) }, ErrRestoreRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r, m := newTestRestorer(t)
			m.answers = c.answers
			if c.setup != nil {
				c.setup(t, r)
			}
			if err := r.begin(context.Background(), c.ontoEmpty, time.Time{}); !errors.Is(err, c.want) {
				t.Fatalf("%v", err)
			}
			if holds(r.live) != "original" || !m.up || strings.Contains(strings.Join(m.did, ","), "stop") {
				t.Fatalf("something changed: %v", m.did)
			}
		})
	}
}

// A folder that is not a whole database must never take the place of the one in use.
func TestUndoNeedsAWholeDatabase(t *testing.T) {
	r, m := newTestRestorer(t)
	if err := r.undo(context.Background()); !errors.Is(err, ErrNoUnfinishedRestore) {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.aside(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.undo(context.Background()); !errors.Is(err, ErrNothingAside) || holds(r.live) != "original" || !m.up {
		t.Fatalf("%v, in its place %q", err, holds(r.live))
	}
}

func TestReplacedDatabasesStayAWeek(t *testing.T) {
	live := filepath.Join(t.TempDir(), "data")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, dir := range []string{live, live + ".replaced-20261217T110000Z", live + ".replaced-20261217T130000Z", live + ".replaced-mine", live + ".given-up"} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeExpired(live, now); err != nil {
		t.Fatal(err)
	}
	for dir, stays := range map[string]bool{live: true, live + ".replaced-20261217T110000Z": false, live + ".replaced-20261217T130000Z": true,
		live + ".replaced-mine": true, live + ".given-up": false} {
		if exists(dir) != stays {
			t.Errorf("%s: %t", dir, !stays)
		}
	}
}

func TestTheFullBackupIsWeekly(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 0, 5, 0, time.UTC)
	full := func(day int) placeSample {
		return placeSample{backups: []copyOf{{full: true, start: time.Date(2026, 12, day, 1, 0, 3, 0, time.UTC)}, {start: now.Add(-time.Hour)}}}
	}
	for want, p := range map[string][]placeSample{"diff": {full(21), full(26)}, "full": {full(20), full(1), {}, {code: 99}}} {
		for _, sample := range p {
			if got := nextBackup(sample, now); got != want {
				t.Errorf("%+v: %s", sample, got)
			}
		}
	}
}

func TestARestoredCopyMustMatch(t *testing.T) {
	live := contents{Tables: 100, Migration: 930, Users: 1000}
	for c, ok := range map[contents]bool{live: true, {100, 930, 980}: true, {100, 930, 1021}: false, {99, 930, 1000}: false, {100, 929, 1000}: false} {
		if err := c.matches(live); (err == nil) != ok {
			t.Errorf("%s: %v", c, err)
		}
	}
	if (contents{}).matches(contents{}) == nil {
		t.Error("a database without users proves nothing")
	}
}
