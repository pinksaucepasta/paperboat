package metering

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
)

// A machine whose waits follow each other is never let go, and one that is gone is swept no later than its last wait plus
// the offline cutoff.
func TestAMachineIsLetGoBetweenAWaitAndTheOfflineCutoff(t *testing.T) {
	next := machineevents.MaxWait + PresenceFlushEvery + 6*time.Second // a daemon's first reconnect after a drop: cli machineevents minBackoff (1s) + reconnectSpread (5s)
	if cutoff := config.Default().UserMachines.OfflineAfter; presenceQuiet <= next || presenceQuiet+PresenceFlushEvery >= cutoff || presenceBeat+PresenceFlushEvery >= cutoff/2 {
		t.Fatalf("let go after %v: the next wait begins within %v, the cutoff is %v", presenceQuiet, next, cutoff)
	}
}

type presenceFixture struct {
	store *db.DB
	ctx   context.Context
	stamp string
}

func newPresenceFixture(t *testing.T) *presenceFixture {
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	f := &presenceFixture{store: store, ctx: ctx, stamp: fmt.Sprint(time.Now().UnixNano())}
	f.exec(t, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, "wp_user_"+f.stamp)
	return f
}

func (f *presenceFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *presenceFixture) machine(t *testing.T, name, state string, age time.Duration) string {
	t.Helper()
	id := "wp_" + name + "_" + f.stamp
	f.exec(t, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
VALUES($1,$2,'env_'||$1,'wp-'||left(md5($1),12),'linux','amd64','/w',$3::text,'occupied',$3::text='online',now()-make_interval(secs=>$4::float8))`, id, "wp_user_"+f.stamp, state, age.Seconds())
	return id
}

type presenceRow struct {
	xmin, state, server string
	version             int64
	age                 float64 // seconds since it was last seen, 0 for one that is held
}

func (f *presenceFixture) read(t *testing.T, id string) (r presenceRow) {
	t.Helper()
	var server sql.NullString
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT xmin::text,state,presence_server,version,extract(epoch FROM now()-least(last_seen_at,now())) FROM paperboat.user_machines WHERE id=$1`, id).Scan(&r.xmin, &r.state, &server, &r.version, &r.age); err != nil {
		t.Fatal(err)
	}
	r.server = server.String
	return r
}

func waitAndFlush(t *testing.T, ctx context.Context, repo *RuntimeRepository, machines ...string) {
	t.Helper()
	for _, id := range machines {
		if err := repo.TouchMachinePresence(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.FlushPresence(ctx); err != nil {
		t.Fatal(err)
	}
}

// quiet makes the repository believe that the machine's last wait began ago.
func quiet(repo *RuntimeRepository, id string, ago time.Duration) {
	repo.presence.mu.Lock()
	defer repo.presence.mu.Unlock()
	repo.presence.machines[id].seen = time.Now().Add(-ago)
}

// The held machine-events wait is an idle machine's presence: its first one is written, those after it write nothing, and
// what else writes the machine's row leaves it held. It never brings an offline machine online (that takes an observation,
// which also restores the capabilities). A machine that went quiet was last seen when its last wait began.
func TestAHeldMachineIsWrittenOnceOnPostgres(t *testing.T) {
	f := newPresenceFixture(t)
	repo := NewRuntimeRepository(f.store, time.Hour)
	id := f.machine(t, "machine", "offline", time.Hour)
	waitAndFlush(t, f.ctx, repo, id)
	if got := f.read(t, id); got.state != "offline" || got.server != "" || got.age < 1800 {
		t.Fatalf("a wait changed an offline machine: %+v", got)
	}
	observe := func() {
		t.Helper()
		if err := repo.RecordRuntimeObservation(f.ctx, RuntimeObservation{EnvironmentID: "env_" + id, MachineID: id, ObservedAt: time.Now().UTC(), Capabilities: []string{"terminal_host"}}); err != nil {
			t.Fatal(err)
		}
	}
	observe()
	online := f.read(t, id)
	waitAndFlush(t, f.ctx, repo, id)
	held := f.read(t, id)
	if held.state != "online" || held.server == "" || held.version != online.version {
		t.Fatalf("the wait of an online machine: %+v -> %+v", online, held)
	}
	waitAndFlush(t, f.ctx, repo, id)
	if got := f.read(t, id); got.xmin != held.xmin {
		t.Fatal("the next wait of a held machine wrote its row")
	}
	f.exec(t, `UPDATE paperboat.user_machines SET last_seen_at=now()-interval '1 hour',alias=alias||'-x' WHERE id=$1`, id)
	if got := f.read(t, id); got.server != held.server || got.age != 0 {
		t.Fatalf("another write of the row ended the hold: %+v", got)
	}
	quiet(repo, id, 80*time.Second)
	waitAndFlush(t, f.ctx, repo)
	if got := f.read(t, id); got.server != "" || got.age < 79 || got.age > 90 || got.state != "online" {
		t.Fatalf("a quiet machine: %+v, want last seen 80 s ago", got)
	}
	waitAndFlush(t, f.ctx, repo, id)
	if err := repo.MarkRuntimeOffline(f.ctx, "env_"+id, id); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, id); got.server != "" || got.state != "offline" || got.age > 60 {
		t.Fatalf("a machine that said goodbye: %+v", got)
	}
}

// Two servers: the one the machine waits at last vouches for it, the other's letting go changes nothing, and one that
// lost the machine claims it again when it comes back, however soon.
func TestTheServerOfTheLastWaitHoldsTheMachineOnPostgres(t *testing.T) {
	f := newPresenceFixture(t)
	id := f.machine(t, "moving", "online", time.Second)
	hub := machineevents.NewHub(f.store.Pool(), f.store.Direct())
	listening, stop := context.WithCancel(f.ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for listening.Err() == nil {
			_ = hub.ListenFor(listening, time.Minute)
		}
	}()
	defer func() { stop(); <-stopped }()
	first, second := NewRuntimeRepository(f.store, time.Hour), NewRuntimeRepository(f.store, time.Hour)
	first.Events = hub
	waitAndFlush(t, f.ctx, first, id)
	var count atomic.Int64
	f.store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
		count.Add(1)
		return ctx, func(string) {}
	})
	statements := func(run func()) int64 {
		before := count.Load()
		run()
		return count.Load() - before
	}
	for deadline := time.Now().Add(10 * time.Second); statements(func() { waitAndFlush(t, f.ctx, first, id) }) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the waits of a held machine still reach the database")
		}
	}
	a := f.read(t, id).server
	waitAndFlush(t, f.ctx, second, id)
	if b := f.read(t, id).server; b == a || b == "" {
		t.Fatalf("the machine moved from server %q to %q", a, b)
	}
	for deadline := time.Now().Add(10 * time.Second); f.read(t, id).server != a; time.Sleep(10 * time.Millisecond) {
		waitAndFlush(t, f.ctx, first, id)
		if time.Now().After(deadline) {
			t.Fatal("the first server never noticed that it lost the machine")
		}
	}
	quiet(second, id, 80*time.Second)
	waitAndFlush(t, f.ctx, second)
	if got := f.read(t, id); got.server != a {
		t.Fatalf("the second server let go of a machine the first one holds: %+v", got)
	}
}

// A flush never waits on a row another transaction holds and takes no row-lock order of its own: that machine is claimed
// by a later flush, the rest at once. Two statements that touch many machines (this flush, the offline sweep) therefore
// cannot deadlock.
func TestPresenceFlushSkipsRowsAnotherTransactionHoldsOnPostgres(t *testing.T) {
	f := newPresenceFixture(t)
	locked, free := f.machine(t, "locked", "online", 80*time.Second), f.machine(t, "free", "online", 80*time.Second)
	holder, err := f.store.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.ExecContext(f.ctx, `SELECT 1 FROM paperboat.user_machines WHERE id=$1 FOR UPDATE`, locked); err != nil {
		t.Fatal(err)
	}
	repo := NewRuntimeRepository(f.store, time.Hour)
	flushCtx, stop := context.WithTimeout(f.ctx, 5*time.Second)
	defer stop()
	waitAndFlush(t, flushCtx, repo, locked, free)
	if f.read(t, free).server == "" || f.read(t, locked).server != "" {
		t.Fatalf("free %+v (want held), locked %+v (want skipped)", f.read(t, free), f.read(t, locked))
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	waitAndFlush(t, f.ctx, repo)
	if f.read(t, locked).server == "" {
		t.Fatal("the machine whose row was locked waits for its next wait")
	}
}
