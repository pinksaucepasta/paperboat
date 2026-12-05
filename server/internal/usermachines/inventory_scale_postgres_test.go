package usermachines

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// An inventory page loads its machines and their access description in a fixed number of queries, whatever the
// page size: 100 machines (a third of them revoked/offline, as a long-lived test account collects) list well under
// 300 ms. The per-machine Get it used to run per row took seconds.
//
// A latency budget: tools/ci-job.sh runs it alone (PAPERBOAT_PERF_TESTS=1, no -race, no neighbour packages), and
// it skips in the main test step.
func TestMachineInventoryListsAHundredMachinesWithoutPerRowQueriesOnPostgres(t *testing.T) {
	if os.Getenv("PAPERBOAT_PERF_TESTS") == "" {
		t.Skip("set PAPERBOAT_PERF_TESTS=1 (tools/ci-job.sh runs it serially, without -race, beside no other package)")
	}
	store := testStore(t)
	ctx := t.Context()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "inv_scale_owner_" + suffix
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE user_id=$1`, owner)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, owner, owner+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) SELECT 'inv_env_'||g||'_'||$1,'inv_env_'||g||'_'||$1,$2 FROM generate_series(1,100) g`, suffix, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation)
 SELECT 'inv_machine_'||g||'_'||$1,$2,'inv_env_'||g||'_'||$1,'machine-'||g,'linux','amd64','/w',
  CASE WHEN g%3=0 THEN 'pending' WHEN g%3=1 THEN 'online' ELSE 'offline' END,
  CASE WHEN g%3=0 THEN 'released' ELSE 'occupied' END, g%3=1, 1 FROM generate_series(1,100) g`, suffix, owner); err != nil {
		t.Fatal(err)
	}
	service := New(store, nil, Policy{}, nil)
	list := func() ([]UserMachine, time.Duration) {
		started := time.Now()
		items, total, _, err := service.ListInventory(ctx, owner, InventoryOptions{Limit: 100})
		if err != nil || total != 100 || len(items) != 100 {
			t.Fatalf("inventory: %d of %d err=%v", len(items), total, err)
		}
		return items, time.Since(started)
	}
	// Pairing allocates each machine's local address lease (listing only reads it).
	if _, err := store.SQL().ExecContext(ctx, `SELECT paperboat.ensure_machine_address_leases($1, ARRAY(SELECT id FROM paperboat.user_machines WHERE user_id=$1))`, owner); err != nil {
		t.Fatal(err)
	}
	first, firstElapsed := list()
	if firstElapsed >= time.Second {
		t.Fatalf("first inventory of a fresh 100-machine account took %v, want under 1s", firstElapsed)
	}
	t.Logf("first list: %d machines in %v", len(first), firstElapsed)
	// The median of five lists, each a fresh computation rather than the shared flight: one slow list on a host
	// busy with other packages' tests is not the plan, a list that takes seconds is slow in every run.
	var items []UserMachine
	var runs []time.Duration
	for range 5 {
		time.Sleep(inventoryShareWindow)
		var elapsed time.Duration
		items, elapsed = list()
		runs = append(runs, elapsed)
	}
	slices.Sort(runs)
	if elapsed := runs[len(runs)/2]; elapsed > 300*time.Millisecond {
		t.Fatalf("listing 100 machines took a median of %v (runs %v), want under 300ms", elapsed, runs)
	}
	for _, item := range items {
		if !item.CanManage || len(item.Permissions) == 0 || item.AssignedIP == "" {
			t.Fatalf("machine %s lost its access description: manage=%v permissions=%v ip=%q", item.ID, item.CanManage, item.Permissions, item.AssignedIP)
		}
	}
	// A team-scoped list takes its candidates from that team only: the account's 100 personal machines ran six
	// team access functions each there, 4.5-7 s per team list on production (2026-11-16), and every daemon lists
	// each of its teams on every refresh.
	team := "inv-scale-team-" + suffix
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, `DELETE FROM paperboat.team_members WHERE team_id=$1`, `DELETE FROM paperboat.teams WHERE team_id=$1`} {
			_, _ = store.SQL().ExecContext(context.Background(), q, team)
		}
	})
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, []any{team, owner}},
		{`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end)
 VALUES('bw_'||$1,$1,'active','team',5,now()-interval '1 hour',now()+interval '1 hour')`, []any{team}},
		{`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, []any{team, owner}},
	} {
		if _, err := store.SQL().ExecContext(ctx, step.query, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	started := time.Now()
	teamItems, teamTotal, _, err := service.ListInventory(teamCtx, owner, InventoryOptions{Limit: 100})
	if teamElapsed := time.Since(started); err != nil || teamTotal != 0 || len(teamItems) != 0 || teamElapsed > 100*time.Millisecond {
		t.Fatalf("team list of an account with 100 personal machines: %d of %d in %v err=%v, want none under 100ms", len(teamItems), teamTotal, teamElapsed, err)
	}
}

// An unscoped list costs what the account's own candidates cost, not what every machine in the database costs: the
// planner once ran the access functions on every machine before applying the candidate list, 1 s per list on prod
// at ~300 machines in total (2026-11-12). Here a 10-machine account lists beside another account's 2,000 machines.
func TestMachineInventoryIgnoresOtherAccountsMachinesOnPostgres(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, crowd := "inv_fence_owner_"+suffix, "inv_fence_crowd_"+suffix
	t.Cleanup(func() {
		for _, account := range []string{owner, crowd} {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE user_id=$1`, account)
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_environments WHERE owner_user_id=$1`, account)
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
		}
	})
	for account, n := range map[string]int{owner: 10, crowd: 2000} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) SELECT $1||'_env_'||g,$1||'_env_'||g,$1 FROM generate_series(1,$2::int) g`, account, n); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation)
 SELECT $1||'_m_'||g,$1,$1||'_env_'||g,'machine-'||g,'linux','amd64','/w','online','occupied',true,1 FROM generate_series(1,$2::int) g`, account, n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `ANALYZE paperboat.user_machines`); err != nil {
		t.Fatal(err)
	}
	service := New(store, nil, Policy{}, nil)
	var elapsed time.Duration
	for range 3 { // the best of three: one slow run on a shared test host is not the plan
		started := time.Now()
		items, total, _, err := service.ListInventory(ctx, owner, InventoryOptions{Limit: 200})
		if err != nil || total != 10 || len(items) != 10 {
			t.Fatalf("inventory: %d of %d err=%v", len(items), total, err)
		}
		if run := time.Since(started); elapsed == 0 || run < elapsed {
			elapsed = run
		}
		time.Sleep(inventoryShareWindow) // a fresh computation each time, not the shared flight
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("listing 10 machines beside 2,000 others took %v, want under 200ms", elapsed)
	}
	t.Logf("10 machines beside 2,000 others: %v", elapsed)
}
