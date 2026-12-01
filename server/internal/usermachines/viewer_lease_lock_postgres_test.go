package usermachines

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// A viewer's first sight of a machine allocates its local address under the account's advisory lock. A burst can queue
// on that lock past lock_timeout (55P03); the allocation is idempotent, so it runs again and the machine list does not
// fail. The lock is held here for longer than one lock_timeout and shorter than two.
func TestViewerLeaseWaitsOutALockTimeoutPostgres(t *testing.T) {
	f := newLeaseFixture(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	account := "lease_lock_" + suffix
	f.account(account, 1)
	const bound = time.Second
	short, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"), LockTimeout: bound})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { short.Close() })
	holder, err := f.store.Pool().Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(f.ctx, `SELECT pg_advisory_xact_lock(hashtextextended('machine_address:' || $1, 0))`, account); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	started := time.Now()
	release := time.AfterFunc(bound+bound/2, func() { released <- holder.Rollback(context.Background()) })
	defer release.Stop()
	machine, leased := account+"_m1", &UserMachine{}
	if err := New(short, nil, Policy{}, nil).ensureViewerLeases(f.ctx, account, []string{machine}, map[string]*UserMachine{machine: leased}); err != nil {
		t.Fatalf("lease under a held account lock: %v after %v", err, time.Since(started))
	}
	if waited := time.Since(started); waited < bound+bound/4 {
		t.Fatalf("the lease did not wait past one lock_timeout: %v", waited)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if leased.AssignedIP == "" {
		t.Fatal("no address assigned")
	}
}
