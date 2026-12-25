package usermachines

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/metering"
)

// The console of a team member who has no machine hears every change of a machine the team can use, and nothing after the
// membership ends. An update state, which moved no topic before, does not wake the account's daemons.
func TestInventoryWaitHearsATeamMachinePostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	service := New(f.store, audit.NewWriter(f.store), Policy{OfflineAfter: 90 * time.Second}, nil)
	runtime := metering.NewRuntimeRepository(f.store, 45*time.Second)
	environment := "env_" + f.suffix
	member, stranger := "iw_member_"+f.suffix, "iw_stranger_"+f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@example.test','active' FROM unnest($1::text[]) x`, []string{member, stranger})
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_members WHERE account_id=$1`, member)
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=ANY($1)`, []string{member, stranger})
	})
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.teamOne, member)
	var installation int64
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT installation_generation FROM paperboat.user_machines WHERE id=$1`, f.machine).Scan(&installation); err != nil {
		t.Fatal(err)
	}

	// Before the first answer: a machine's first last_seen_at moves the topic by itself.
	exec(`UPDATE paperboat.user_machines SET last_seen_at=now()-interval '91 seconds' WHERE id=$1`, f.machine)

	hub := machineevents.NewHub(f.store.Pool(), f.store.Direct())
	ctx, stop := context.WithCancel(f.ctx)
	defer stop()
	first := hub.Watch("account:" + member) // before the listener: its start wakes only who already watches
	go func() {
		for ctx.Err() == nil {
			_ = hub.ListenFor(ctx, 10*time.Second)
		}
	}()
	if woken, err := first.Wait(ctx, 10*time.Second); err != nil || !woken { // LISTEN took effect
		t.Fatalf("the listener never started: %v %v", woken, err)
	}
	first.Close()

	known := map[string]string{}
	for _, account := range []string{member, stranger} {
		generation, err := hub.WaitInventory(ctx, account, "s_"+account, "", time.Second)
		if err != nil || generation == "" {
			t.Fatalf("first answer = %q %v", generation, err)
		}
		known[account] = generation
	}
	// change runs while both accounts wait: only the member's wait may end with a new generation, and at once.
	change := func(what string, heard bool, run func() error) {
		t.Helper()
		type answer struct {
			generation string
			err        error
			at         time.Time
		}
		answers := map[string]chan answer{member: make(chan answer, 1), stranger: make(chan answer, 1)}
		for account, out := range answers {
			go func() {
				generation, err := hub.WaitInventory(ctx, account, "s_"+account, known[account], 2*time.Second)
				out <- answer{generation, err, time.Now()}
			}()
		}
		for !hub.Watching("account:"+member) || !hub.Watching("account:"+stranger) {
			if ctx.Err() != nil {
				t.Fatalf("%s: a wait ended before the change", what)
			}
			time.Sleep(time.Millisecond)
		}
		if err := run(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		done := time.Now()
		got := <-answers[member]
		if got.err != nil || (got.generation != known[member]) != heard {
			t.Fatalf("%s: member's answer %+v (known %s), want heard=%v", what, got, known[member], heard)
		}
		if took := got.at.Sub(done); heard && took > time.Second {
			t.Fatalf("%s: the member heard it after %v", what, took)
		}
		known[member] = got.generation
		if other := <-answers[stranger]; other.err != nil || other.generation != known[stranger] {
			t.Fatalf("%s woke an account that cannot see the machine: %+v", what, other)
		}
	}
	observe := func() error {
		return runtime.RecordRuntimeObservation(ctx, metering.RuntimeObservation{EnvironmentID: environment, MachineID: f.machine, Capabilities: []string{"terminal_host"}})
	}
	update := validUpdateObservation()
	update.InstallationGeneration, update.ObservedAt = uint64(installation), time.Now().UTC().Add(-2*time.Minute)
	report := func(operation, state string) func() error {
		return func() error {
			update.OperationID, update.State, update.ObservedAt = operation, state, update.ObservedAt.Add(time.Minute)
			return service.RecordUpdateObservation(ctx, environment, f.machine, update)
		}
	}
	update.TargetVersion = "2026.08.18.2"
	change("silent machine swept offline", true, func() error {
		return service.sweepStaleMachines(ctx)
	})
	change("back online", true, observe)
	change("goodbye", true, func() error { return runtime.MarkRuntimeOffline(ctx, environment, f.machine) })
	change("online again", true, observe)
	change("rename", true, func() error {
		exec(`UPDATE paperboat.user_machines SET alias=$2 WHERE id=$1`, f.machine, "iw-"+f.suffix)
		return nil
	})
	inventory := func() (generation int64) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(generation),0) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='inventory'`, member).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		return generation
	}
	before := inventory()
	change("first update report", true, report("iw-update-op-1", "deferred"))
	change("same update state rewritten", false, report("iw-update-op-2", "deferred"))
	change("update started", true, report("iw-update-op-3", "activating"))
	if after := inventory(); after != before {
		t.Fatalf("update reports moved the inventory topic every daemon re-lists on: %d -> %d", before, after)
	}
	change("membership ended", true, func() error {
		exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, member)
		return nil
	})
	change("goodbye after the membership ended", false, func() error { return runtime.MarkRuntimeOffline(ctx, environment, f.machine) })
}
