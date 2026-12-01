package billing_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// G-23: right after Checkout the console GET and the Stripe webhook both opened the first usage window of a
// workspace with no row yet; the loser's plain INSERT failed with 23505 and the GET returned 503
// billing_unavailable. Concurrent creators, read committed and serializable alike, now converge on one row, also when
// each holds the row for a while: a serializable creator that waited fails with 40001 and is replayed until it passes.
func TestConcurrentFirstUsageWindowCreatorsConvergeOnOneRow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	user := "usr_uw_race_" + x
	workspace := "personal:" + user
	insertUser(t, store, user, user+"@example.test")
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_usage_periods WHERE workspace_id=$1`, workspace)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, workspace)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	service := billing.NewWorkspaceService(store, nil, "")
	// A Free workspace row with no usage window yet, as EnsureWorkspace leaves it; only the window is raced.
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_workspaces(id,user_id) VALUES($1,$2)`, workspace, user); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	const n = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			run := store.InTx
			if i%2 == 0 {
				run = store.InReadCommittedTx
			}
			errs <- run(ctx, func(ctx context.Context, tx *db.Tx) error {
				if _, _, err := service.DebitWorkspaceBandwidthTx(ctx, tx, workspace, 1, at); err != nil {
					return err
				}
				// A commit that takes a while, as on a busy database: every writer of the window's row queues behind it.
				_, err := tx.Exec(ctx, `SELECT pg_sleep(0.03)`)
				return err
			})
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent window creator: %v", err)
		}
	}
	var rows int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.billing_workspace_usage_periods WHERE workspace_id=$1`, workspace).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("usage window rows = %d, want 1", rows)
	}
}
