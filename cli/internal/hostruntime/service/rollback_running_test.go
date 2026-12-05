package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func init() {
	// Every replace rollback in this package's tests proves restored roles keep running: keep that short.
	rollbackRunningSettle, rollbackRunningPoll = 20*time.Millisecond, time.Millisecond
}

// exitsOnceComponent looks running at the restore, then exits once (a hostd that handed its listeners over).
type exitsOnceComponent struct {
	*fakeTransactionalComponent
	inspects int
}

func (c *exitsOnceComponent) Inspect(ctx context.Context) (NativeComponentStatus, error) {
	c.inspects++
	if c.inspects == 2 {
		_ = c.fakeTransactionalComponent.Stop(ctx)
	}
	return c.fakeTransactionalComponent.Inspect(ctx)
}

func restoredJournal(ids ...string) lifecycleJournal {
	journal := lifecycleJournal{Operation: lifecycleReplace}
	for _, id := range ids {
		journal.Order = append(journal.Order, id)
		journal.Before = append(journal.Before, NativeComponentStatus{ID: id, Installed: true, Enabled: true, Running: true})
	}
	return journal
}

func newRestoredFake(id string, running bool) *fakeTransactionalComponent {
	calls := []string{}
	return &fakeTransactionalComponent{id: id, calls: &calls, callMu: &sync.Mutex{}, fail: map[string]error{},
		status: NativeComponentStatus{ID: id, Installed: true, Running: running}}
}

// G-25 on every platform: a restored role that exits after the restore is started again before the rollback ends.
func TestRollbackRestartsRoleThatExitsAfterRestore(t *testing.T) {
	hostd := &exitsOnceComponent{fakeTransactionalComponent: newRestoredFake("hostd", true)}
	manager := &LifecycleManager{}
	err := manager.keepRestoredRunning(context.Background(), restoredJournal("hostd"), map[string]TransactionalComponent{"hostd": hostd}, "")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := hostd.fakeTransactionalComponent.Inspect(context.Background()); !status.Running {
		t.Fatal("hostd left down")
	}
}

// A role that will not start fails the rollback loudly instead of reporting the previous state back.
func TestRollbackFailsWhileRestoredRoleStaysDown(t *testing.T) {
	hostd := newRestoredFake("hostd", false)
	hostd.fail["start"] = errors.New("service will not start")
	manager := &LifecycleManager{}
	err := manager.keepRestoredRunning(context.Background(), restoredJournal("hostd"), map[string]TransactionalComponent{"hostd": hostd}, "")
	if !errors.Is(err, ErrLifecycleUncertain) {
		t.Fatalf("err = %v", err)
	}
	if got := len(*hostd.calls); got != rollbackRunningAttempts {
		t.Fatalf("starts = %d, want %d", got, rollbackRunningAttempts)
	}
}
