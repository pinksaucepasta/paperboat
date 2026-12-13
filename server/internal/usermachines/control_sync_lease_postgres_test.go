package usermachines

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaddress"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type leaseFixture struct {
	t     *testing.T
	ctx   context.Context
	store *db.DB
	exec  func(query string, args ...any)
}

func newLeaseFixture(t *testing.T) leaseFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return leaseFixture{t: t, ctx: ctx, store: store, exec: func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}}
}

// account makes an active user with n machines <user>_m1..n.
func (f leaseFixture) account(user string, n int) {
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	// Triggers are off for this bulk insert (the exhaustion test makes 65,024 machines in one statement, and the peer
	// policy row triggers would run for each): only the address leases are under test.
	err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
SELECT $1||'_m'||g,$1,$1||'_e'||g,'m-'||g,'linux','amd64','/w','online','occupied',true FROM generate_series(1,$2) g`, user, n)
		return err
	})
	if err != nil {
		f.t.Fatalf("insert machines: %v", err)
	}
	// The machines (up to 65,024 in the exhaustion test) would otherwise stay in the shared test database and slow every
	// later test (the team machine list timed out at 30 s). Triggers and cascades are off for the machine rows only: the
	// user is deleted with its cascades, or its topic bumps stay behind and the worker's next fold fails on their foreign key.
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		err := f.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
				return err
			}
			for _, statement := range []string{
				`DELETE FROM paperboat.control_sync_leases WHERE account_id=$1 OR machine_id LIKE $1||'\_m%'`,
				// Foreign keys are off too: the leases' topic bumps would stay behind without their user, and the
				// worker's fold of them into account_topic_base then fails with 23503.
				`DELETE FROM paperboat.account_topic_bumps WHERE account_id=$1`,
				`DELETE FROM paperboat.account_topic_base WHERE account_id=$1`,
				`DELETE FROM paperboat.user_machines WHERE user_id=$1`,
			} {
				if _, err := tx.Exec(ctx, statement, user); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			_, err = f.store.SQL().ExecContext(ctx, `DELETE FROM paperboat.users WHERE id=$1`, user)
		}
		if err != nil {
			f.t.Errorf("lease fixture cleanup of %s: %v", user, err)
		}
	})
}

// The fixture deletes its account with foreign keys off, so its cleanup must remove every row that refers to the
// account: an orphan topic bump made the worker's fold (and so a test that runs after this one) fail with 23503.
func TestLeaseFixtureCleanupLeavesNoOrphanTopicBumpsOnPostgres(t *testing.T) {
	f := newLeaseFixture(t)
	user := "lease_orphan_" + fmt.Sprint(time.Now().UnixNano())
	t.Run("fixture", func(t *testing.T) {
		g := newLeaseFixture(t)
		g.account(user, 2)
		g.slots(t, user, user+"_m1")
		var bumps int
		if err := g.store.SQL().QueryRowContext(g.ctx, `SELECT count(*) FROM paperboat.account_topic_bumps WHERE account_id=$1`, user).Scan(&bumps); err != nil || bumps == 0 {
			t.Fatalf("a lease published %d topic bumps (%v); the test needs some", bumps, err)
		}
	})
	var orphans int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.account_topic_bumps b WHERE NOT EXISTS (SELECT 1 FROM paperboat.users u WHERE u.id=b.account_id)`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("%d topic bumps of deleted accounts left behind (%v)", orphans, err)
	}
	if err := New(f.store, nil, Policy{}, nil).foldAccountTopicBumps(f.ctx); err != nil {
		t.Fatalf("fold after the fixture's cleanup: %v", err)
	}
}

// slots allocates (or reads) the account's leases for machines and returns machine -> slot.
func (f leaseFixture) slots(t *testing.T, account string, machines ...string) map[string]int {
	t.Helper()
	rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT leased_machine,leased_slot FROM paperboat.ensure_machine_address_leases($1,$2::text[])`, account, machines)
	if err != nil {
		t.Fatalf("ensure leases of %s: %v", account, err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var machine string
		var slot int
		if err := rows.Scan(&machine, &slot); err != nil {
			t.Fatal(err)
		}
		out[machine] = slot
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Machine addresses are per account (PLAN 3b "Multi-account hosts", migration 199): the machine list only reads leases
// (allocating inside it took a table lock per list: 29 s for a 100-machine account), two accounts get the same slot
// number, a clash inside an account is resolved by the next free slot of that account, 200 allocations at once in one
// account get distinct slots, one account's open allocation does not hold up another's, and a deleted machine's slot is
// free again at once (no quarantine).
func TestMachineAddressLeasesArePerAccountOnPostgres(t *testing.T) {
	f := newLeaseFixture(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	a, b := "lease_a_"+suffix, "lease_b_"+suffix
	f.account(a, 1000)
	f.account(b, 2)

	started := time.Now()
	items, total, _, err := New(f.store, nil, Policy{}, nil).ListInventory(workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"}), a, InventoryOptions{Limit: 200})
	if err != nil || len(items) != 200 || total != 1000 || time.Since(started) > 5*time.Second {
		t.Fatalf("first list of a 1,000-machine account: %d items, total %d, %v after %v", len(items), total, err, time.Since(started))
	}
	var leases int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.control_sync_leases WHERE account_id=$1`, a).Scan(&leases); err != nil || leases != 0 {
		t.Fatalf("listing allocated %d leases (%v); only pairing and a viewer's first sight of an approved machine does", leases, err)
	}

	// Two accounts, the same slot number: the first of the machine block of each, 127.100.1.1.
	first := f.slots(t, a, a+"_m1")[a+"_m1"]
	other := f.slots(t, b, b+"_m1")[b+"_m1"]
	if first != 257 || other != 257 || machineaddress.FromSlot(first).String() != "127.100.1.1" {
		t.Fatalf("first leases: account A slot %d, account B slot %d; want both 257 (127.100.1.1)", first, other)
	}
	// A clash inside an account is resolved by that account: its next machine gets the next free slot, the same
	// machine keeps its slot, and the other account is not touched.
	if got := f.slots(t, a, a+"_m1", a+"_m2"); got[a+"_m1"] != 257 || got[a+"_m2"] != 258 {
		t.Fatalf("account A after a second machine: %v, want m1=257 m2=258", got)
	}
	if got := f.slots(t, b, b+"_m1", b+"_m2"); got[b+"_m1"] != 257 || got[b+"_m2"] != 258 {
		t.Fatalf("account B: %v, want m1=257 m2=258 (its own numbering)", got)
	}
	// The slot of a machine another account owns is not the viewer's until the viewer allocates its own.
	if got := f.slots(t, b, a+"_m1"); got[a+"_m1"] != 259 {
		t.Fatalf("account B's lease for A's machine: %v, want its next free slot 259", got)
	}

	// 200 allocations at once in one account, through the machine list's own lease call: distinct addresses, no error.
	machines := make([]string, 0, 200)
	for i := 3; i <= 202; i++ {
		machines = append(machines, fmt.Sprintf("%s_m%d", a, i))
	}
	service := New(f.store, nil, Policy{}, nil)
	var wg sync.WaitGroup
	results := make(chan map[string]string, len(machines))
	for _, machine := range machines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			leased := &UserMachine{}
			if err := service.ensureViewerLeases(f.ctx, a, []string{machine}, map[string]*UserMachine{machine: leased}); err != nil {
				results <- nil
				t.Errorf("concurrent allocation for %s: %v", machine, err)
				return
			}
			if leased.AssignedIP == "" {
				results <- nil
				return
			}
			results <- map[string]string{machine: leased.AssignedIP}
		}()
	}
	wg.Wait()
	close(results)
	seen := map[string]string{}
	for got := range results {
		for machine, address := range got {
			if previous, taken := seen[address]; taken {
				t.Fatalf("address %s went to both %s and %s", address, previous, machine)
			}
			seen[address] = machine
		}
	}
	if len(seen) != len(machines) {
		t.Fatalf("%d of %d concurrent allocations returned a slot", len(seen), len(machines))
	}

	// One account's allocation transaction stays open; another account's must not wait for it.
	holder, err := f.store.Pool().Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(f.ctx, `SELECT paperboat.ensure_machine_address_leases($1,ARRAY[$2]::text[])`, a, a+"_m500"); err != nil {
		t.Fatal(err)
	}
	other2, err := f.store.Pool().Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other2.Rollback(context.Background())
	if _, err := other2.Exec(f.ctx, `SET LOCAL lock_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := other2.Exec(f.ctx, `SELECT paperboat.ensure_machine_address_leases($1,ARRAY[$2]::text[])`, b, b+"_m2"); err != nil {
		t.Fatalf("an allocation of another account while one is open: %v (it waited)", err)
	}
	if err := other2.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}

	// A deleted machine's slot is free again at once, and its lease went with it.
	f.exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, a+"_m1")
	var remaining int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.control_sync_leases WHERE machine_id=$1`, a+"_m1").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("leases left for a deleted machine: %d, %v (account B's lease for it should go too)", remaining, err)
	}
	if got := f.slots(t, a, a+"_m900"); got[a+"_m900"] != 257 {
		t.Fatalf("after machine m1 was deleted the next allocation got %v, want its freed slot 257", got)
	}
}

// An account has 32,258 machine addresses (127.100.1.1 .. 127.100.127.254 without the .0 and .255 hosts; 127.100.0.0/24
// and 127.100.128.0/17 are reserved); the next machine gets 54000 (program_limit_exceeded), while another account is
// unaffected.
func TestMachineAddressLeasesRunOutPerAccountOnPostgres(t *testing.T) {
	f := newLeaseFixture(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	full, free := "lease_full_"+suffix, "lease_free_"+suffix
	f.account(full, 32259)
	f.account(free, 1)
	// The bulk insert is one account's whole pool; the per-row publish triggers are not what this test measures.
	f.exec(`ALTER TABLE paperboat.control_sync_leases DISABLE TRIGGER USER`)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `ALTER TABLE paperboat.control_sync_leases ENABLE TRIGGER USER`)
	})
	f.exec(`INSERT INTO paperboat.control_sync_leases(account_id,machine_id,address_slot)
SELECT $1,$1||'_m'||n,s FROM (SELECT s,row_number() OVER (ORDER BY s) n FROM generate_series(257,32766) s WHERE s%256 BETWEEN 1 AND 254) x WHERE n<=32258`, full)
	f.exec(`ALTER TABLE paperboat.control_sync_leases ENABLE TRIGGER USER`)
	_, err := f.store.SQL().ExecContext(f.ctx, `SELECT * FROM paperboat.ensure_machine_address_leases($1,ARRAY[$2]::text[])`, full, full+"_m32259")
	if err == nil || !strings.Contains(err.Error(), "54000") {
		t.Fatalf("the 32,259th address of an account: %v, want 54000", err)
	}
	if got := f.slots(t, free, free+"_m1"); got[free+"_m1"] != 257 {
		t.Fatalf("another account while one is full: %v", got)
	}
}

// A lease fixture's cleanup leaves no topic bump of its account: bumps whose user is gone fail the worker's next
// fold on the account_topic_base foreign key, which broke TestAccountTopicBumpsAreFoldedByTheWorkerOnPostgres.
func TestLeaseFixtureCleanupLeavesNoTopicBumps(t *testing.T) {
	store := testStore(t)
	user := "lease_bumps_" + fmt.Sprint(time.Now().UnixNano())
	t.Run("fixture", func(t *testing.T) {
		f := newLeaseFixture(t)
		f.account(user, 1)
		f.exec(`SELECT paperboat.publish_account_topic(ARRAY[$1::text], 'inventory')`, user)
	})
	var left int
	if err := store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM paperboat.account_topic_bumps WHERE account_id=$1`, user).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d topic bumps of the removed account remain (%v)", left, err)
	}
}

// The allocator hands out only the machine block: 127.100.1.1 first, then up the last octet, skipping .255 and .0
// (slots 511 and 512), and a slot outside the block (127.100.0.0/24 or 127.100.128.0/17) is refused by the check.
func TestMachineAddressLeasesUseTheMachineBlockOnPostgres(t *testing.T) {
	f := newLeaseFixture(t)
	user := "lease_block_" + fmt.Sprint(time.Now().UnixNano())
	f.account(user, 255)
	machines := make([]string, 0, 255)
	for i := 1; i <= 255; i++ {
		machines = append(machines, fmt.Sprintf("%s_m%d", user, i))
	}
	slices.Sort(machines) // one call leases the missing machines in id order
	got := f.slots(t, user, machines...)
	for i, machine := range machines {
		want := 257 + i
		if i == 254 {
			want = 513
		}
		if got[machine] != want {
			t.Fatalf("%s: slot %d (%s), want %d (%s)", machine, got[machine], machineaddress.FromSlot(got[machine]), want, machineaddress.FromSlot(want))
		}
	}
	if s := machineaddress.FromSlot(got[machines[0]]).String(); s != "127.100.1.1" {
		t.Fatalf("first machine address %s, want 127.100.1.1", s)
	}
	for _, slot := range []int{2, 256, 511, 512, 32767, 32769} {
		_, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.control_sync_leases SET address_slot=$1 WHERE account_id=$2 AND machine_id=$3`, slot, user, machines[0])
		if err == nil || !strings.Contains(err.Error(), "control_sync_leases_address_slot_check") {
			t.Fatalf("slot %d (%s) outside the machine block: %v, want the check to refuse it", slot, machineaddress.FromSlot(slot), err)
		}
	}
}
