package machineevents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// accountWaitFixture is two accounts, each with one personal machine (account+"_m"), and a hub listening.
type accountWaitFixture struct {
	ctx         context.Context
	database    *db.DB
	hub         *Hub
	mine, other string
	exec        func(query string, args ...any)
}

func newAccountWaitFixture(t *testing.T) *accountWaitFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err = db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	stamp := fmt.Sprint(time.Now().UnixNano())
	f := &accountWaitFixture{ctx: ctx, database: database, mine: "acct_wait_mine_" + stamp, other: "acct_wait_other_" + stamp}
	f.exec = func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	for _, account := range []string{f.mine, f.other} {
		f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
		f.exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,last_seen_at) VALUES ($1,$2,$3,'box','linux','amd64','/workspace','online','occupied',now())`, account+"_m", account, "env_"+account)
		account := account
		t.Cleanup(func() {
			_, _ = database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
		})
	}
	f.hub = NewHub(database.Pool(), database.Direct())
	go func() {
		for ctx.Err() == nil {
			_ = f.hub.ListenFor(ctx, 10*time.Second)
		}
	}()
	waitListening(t, ctx, database)
	return f
}

// An account's wait is answered at once by its own audience-wide topics and by the topics of any machine it owns,
// and never by another account's.
func TestAccountWaitSeesItsAccountAndMachinesOnlyOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	ctx, hub, mine, other, exec := f.ctx, f.hub, f.mine, f.other, f.exec
	known := map[string]int64{TopicInventory: 0, TopicTunnels: 0, TopicTeamInbox: 0}
	// Inserting the machine already moved some topics: start from what the account reads now.
	baseline, err := hub.WaitAccount(ctx, mine, known, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for topic, generation := range baseline {
		known[topic] = generation
	}
	wait := func(maxWait time.Duration) <-chan map[string]int64 {
		out := make(chan map[string]int64, 1)
		go func() {
			changed, err := hub.WaitAccount(ctx, mine, known, maxWait)
			if err != nil {
				t.Error(err)
			}
			out <- changed
		}()
		return out
	}

	// Another account's changes, and a topic the caller did not list, do not answer the wait.
	idle := wait(500 * time.Millisecond)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'tunnels')`, other+"_m")
	exec(`SELECT paperboat.publish_account_topic(ARRAY[$1],'inventory')`, other)
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'recipe')`, mine+"_m")
	if changed := <-idle; len(changed) != 0 {
		t.Fatalf("woken by another account or an unlisted topic: %v", changed)
	}

	// A topic of an owned machine answers at once.
	machineMoved := wait(MaxWait)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	started := time.Now()
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'tunnels')`, mine+"_m")
	select {
	case changed := <-machineMoved:
		if changed[TopicTunnels] != known[TopicTunnels]+1 || len(changed) != 1 || time.Since(started) > 3*time.Second {
			t.Fatalf("machine topic: %v after %v (known %v), want tunnels moved by one at once", changed, time.Since(started), known)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a tunnel change on an owned machine never woke the account wait")
	}
	known[TopicTunnels]++

	// An account topic answers at once too.
	accountMoved := wait(MaxWait)
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	exec(`SELECT paperboat.publish_account_topic(ARRAY[$1],'inventory')`, mine)
	select {
	case changed := <-accountMoved:
		if changed[TopicInventory] != known[TopicInventory]+1 || len(changed) != 1 {
			t.Fatalf("account topic: %v (known %v), want inventory moved by one only", changed, known)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("an account inventory change never woke the account wait")
	}
}

// Only the account's own live personal machines move its answer: a team machine it enrolled (user_id is still the
// enroller's) stays out once the account has left the team, a revoked machine stays out, and another account's machine
// never moves it.
func TestAccountWaitIgnoresTeamRevokedAndForeignMachinesOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	ctx, hub, mine, other, exec := f.ctx, f.hub, f.mine, f.other, f.exec
	team := "awt-" + mine[len(mine)-10:]
	teamMachine, revoked := mine+"_tm", mine+"_rm"
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, other)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, other, mine)
	t.Cleanup(func() {
		c := context.Background()
		_, _ = f.database.SQL().ExecContext(c, `DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1`, team)
		_, _ = f.database.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE id=ANY($1)`, []string{teamMachine, revoked})
		_, _ = f.database.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	for _, m := range [][2]string{{teamMachine, team}, {revoked, ""}} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,regexp_replace(lower($1),'[^a-z0-9]','-','g'),'linux','amd64','/w','online','occupied',true,nullif($3,''))`, m[0], mine, m[1])
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, teamMachine, mine)
	// The account leaves the team and one of its personal machines is revoked.
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, mine)
	exec(`UPDATE paperboat.user_machines SET state='revoked',revoked_at=now(),seat_state='released' WHERE id=$1`, revoked)

	known := map[string]int64{TopicInventory: 0, TopicTunnels: 0, TopicMachineAccess: 0, TopicStoredFiles: 0}
	baseline, err := hub.WaitAccount(ctx, mine, known, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for topic, generation := range baseline {
		known[topic] = generation
	}
	idle := make(chan map[string]int64, 1)
	go func() {
		changed, err := hub.WaitAccount(ctx, mine, known, 2*time.Second)
		if err != nil {
			t.Error(err)
		}
		idle <- changed
	}()
	waitSubscribed(t, hub, accountKey(mine), mine+"_m")
	for _, machine := range []string{teamMachine, revoked, other + "_m"} {
		for _, topic := range []string{"tunnels", "machine_access", "stored_files"} {
			exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],$2)`, machine, topic)
		}
	}
	if changed := <-idle; len(changed) != 0 {
		t.Fatalf("woken by a team machine of a member who left, a revoked machine or another account's machine: %v", changed)
	}
	// The same publish on its live personal machine still answers.
	moved := make(chan map[string]int64, 1)
	go func() {
		changed, err := hub.WaitAccount(ctx, mine, known, MaxWait)
		if err != nil {
			t.Error(err)
		}
		moved <- changed
	}()
	waitSubscribed(t, hub, mine+"_m")
	exec(`SELECT paperboat.publish_machine_topic(ARRAY[$1],'tunnels')`, mine+"_m")
	select {
	case changed := <-moved:
		if changed[TopicTunnels] != known[TopicTunnels]+1 || len(changed) != 1 {
			t.Fatalf("personal machine: %v (known %v), want tunnels moved by one only", changed, known)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a tunnel change on a live personal machine never woke the account wait")
	}
}

// An account holds at most MaxAccountWaits waits; a wait that ends (here, abandoned) gives its slot back.
func TestAccountWaitCapIsReleasedWhenWaitsEndOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	hub, mine := f.hub, f.mine
	known := map[string]int64{TopicInventory: 0}
	baseline, err := hub.WaitAccount(f.ctx, mine, known, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	known[TopicInventory] = baseline[TopicInventory]
	held, abandon := context.WithCancel(f.ctx)
	defer abandon()
	ended := make(chan error, MaxAccountWaits)
	for range MaxAccountWaits {
		go func() { _, err := hub.WaitAccount(held, mine, known, MaxWait); ended <- err }()
	}
	eventually(t, "every wait to hold its slot", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.accountWaits[mine] == MaxAccountWaits
	})
	if _, err := hub.WaitAccount(f.ctx, mine, known, time.Second); err != ErrTooManyWaits {
		t.Fatalf("wait past the cap: err = %v, want ErrTooManyWaits", err)
	}
	abandon()
	for range MaxAccountWaits {
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned wait: err = %v, want context.Canceled", err)
		}
	}
	if _, err := hub.WaitAccount(f.ctx, mine, known, 200*time.Millisecond); err != nil {
		t.Fatalf("wait after the others ended: %v", err)
	}
}

// A held inventory wait reads nothing until its account is notified, a missing or other generation is answered at once,
// and each cap refuses only what is past it.
func TestInventoryWaitIsIdleAndBoundedOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	hub, mine := f.hub, f.mine
	generation, err := hub.WaitInventory(f.ctx, mine, "s1", "", MaxInventoryWait)
	if err != nil || generation == "" {
		t.Fatalf("no generation: %q %v", generation, err)
	}
	started := time.Now()
	if got, err := hub.WaitInventory(f.ctx, mine, "s1", "other", MaxInventoryWait); err != nil || got != generation || time.Since(started) > 5*time.Second {
		t.Fatalf("another generation: %q %v after %v, want %q at once", got, err, time.Since(started), generation)
	}

	pool := f.database.Pool()
	start := pool.Stat().AcquireCount()
	held, abandon := context.WithCancel(f.ctx)
	defer abandon()
	ended := make(chan error, MaxAccountInventoryWaits)
	hold := func(session string, n int) {
		for range n {
			go func() { _, err := hub.WaitInventory(held, mine, session, generation, MaxInventoryWait); ended <- err }()
		}
	}
	waiting := func(n int) func() bool {
		return func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.subs[accountKey(mine)]) == n
		}
	}
	hold("s1", MaxSessionInventoryWaits)
	eventually(t, "the session's waits", waiting(MaxSessionInventoryWaits))
	if _, err := hub.WaitInventory(f.ctx, mine, "s1", "", time.Second); err != ErrTooManyWaits {
		t.Fatalf("past the session cap: %v", err)
	}
	for n := MaxSessionInventoryWaits; n < MaxAccountInventoryWaits; n += MaxSessionInventoryWaits {
		hold(fmt.Sprint("more", n), MaxSessionInventoryWaits)
	}
	eventually(t, "the account's waits", waiting(MaxAccountInventoryWaits))
	if _, err := hub.WaitInventory(f.ctx, mine, "s9", "", time.Second); err != ErrTooManyWaits {
		t.Fatalf("past the account cap: %v", err)
	}
	if _, err := hub.WaitInventory(f.ctx, f.other, "s1-other", "", time.Second); err != nil {
		t.Fatalf("another account: %v", err)
	}

	// Each held wait reads twice, the second time after it subscribed to its teams, and the other account's once.
	eventually(t, "the first reads to finish", func() bool {
		stat := pool.Stat()
		return stat.AcquireCount()-start >= 2*MaxAccountInventoryWaits+1 && stat.AcquiredConns() == 0
	})
	before := pool.Stat().AcquireCount()
	time.Sleep(time.Second)
	if after := pool.Stat().AcquireCount(); after != before {
		t.Fatalf("%d held waits took %d database connections in a second, want none", MaxAccountInventoryWaits, after-before)
	}
	abandon()
	for range MaxAccountInventoryWaits {
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned wait: %v", err)
		}
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.accountWaits) != 0 || len(hub.subs) != 0 {
		t.Fatalf("ended waits left slots %v or subscriptions %v", hub.accountWaits, hub.subs)
	}
}

// A changed preference answers the app's wait and an open console's at once, and another account's at neither.
func TestPreferenceChangeWakesItsAccountOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	hub, mine, other := f.hub, f.mine, f.other
	console, err := hub.WaitInventory(f.ctx, mine, "s1", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := hub.WaitInventory(f.ctx, other, "s2", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	app := make(chan map[string]int64, 1)
	open := make(chan string, 1)
	go func() {
		changed, err := hub.WaitAccount(f.ctx, mine, map[string]int64{TopicPreferences: 0}, MaxWait)
		if err != nil {
			t.Error(err)
		}
		app <- changed
	}()
	go func() {
		next, err := hub.WaitInventory(f.ctx, mine, "s1", console, MaxInventoryWait)
		if err != nil {
			t.Error(err)
		}
		open <- next
	}()
	eventually(t, "both waits", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.subs[appKey(mine)]) == 2
	})
	started := time.Now()
	if err := f.database.InReadCommittedTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE paperboat.users SET preferences_generation=preferences_generation+1 WHERE id=$1`, mine); err != nil {
			return err
		}
		return NotifyPreferences(ctx, tx, mine)
	}); err != nil {
		t.Fatal(err)
	}
	if changed := <-app; changed[TopicPreferences] != 1 || len(changed) != 1 {
		t.Fatalf("the app's wait: %v, want preferences at 1", changed)
	}
	if next := <-open; next == console {
		t.Fatal("the console's wait did not see the change")
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("answered after %v, want at once", took)
	}
	if got, err := hub.WaitInventory(f.ctx, other, "s2", foreign, 300*time.Millisecond); err != nil || got != foreign {
		t.Fatalf("another account: %q %v, want %q", got, err, foreign)
	}
}
