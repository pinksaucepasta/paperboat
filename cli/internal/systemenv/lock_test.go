package systemenv

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
)

// rootEnv is a Linux layout under root, built the same way in this process and in a helper process.
func rootEnv(root string) Env {
	return Env{GOOS: "linux", Root: root, Getenv: func(string) string { return "" }, Exists: func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}}
}

type refusingManager struct{}

func (refusingManager) Set(context.Context, map[string]string) error {
	return errors.New("set refused")
}
func (refusingManager) Unset(context.Context, []string) error { return errors.New("unset refused") }

// assertLockFree fails unless the record's lock can be taken at once: a change released it.
func assertLockFree(t *testing.T, e Env, step string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	release, err := filelock.Lock(ctx, e.RecordPath()+".lock")
	if err != nil {
		t.Fatalf("%s left the lock held: %v", step, err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

// Another process holding the lock makes Install, Remove and Decline give up after the bounded wait
// with an error that says what to do, changing nothing.
func TestAChangeWaitsOnlyBoundedForAnotherProcessesLock(t *testing.T) {
	shortBudgets(t, 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	e := rootEnv(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(e.RecordPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	release, err := filelock.Lock(context.Background(), e.RecordPath()+".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	changes := map[string]func() ([]string, error){
		"install": func() ([]string, error) { return e.Install(map[string]string{"A": "1"}, nil) },
		"remove":  func() ([]string, error) { return e.Remove(nil) },
		"decline": func() ([]string, error) { return e.Decline(nil) },
	}
	for name, change := range changes {
		start := time.Now()
		_, err := change()
		if !errors.Is(err, errBusy) || err.Error() != "another Paperboat process is changing the machine ENV; try again" {
			t.Fatalf("%s under a held lock: %v", name, err)
		}
		if waited := time.Since(start); waited > 5*time.Second {
			t.Fatalf("%s waited %s for a held lock", name, waited)
		}
	}
	if _, err := os.Lstat(e.RecordPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a change ran without the lock: %v", err)
	}
	if _, err := os.Lstat(e.ExportsPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a change ran without the lock: %v", err)
	}
}

// Every failing change holds the lock while it works and still releases it: a refusing service manager,
// a record that cannot be written. Exists, which Files calls inside every change, probes the lock.
func TestTheLockIsHeldAndThenFreeOnEveryFailedChange(t *testing.T) {
	e := rootEnv(t.TempDir())
	var held, free bool
	var probeErr error
	stat := e.Exists
	e.Exists = func(path string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		release, err := filelock.Lock(ctx, e.lockPath())
		switch {
		case err == nil:
			free = true
			probeErr = errors.Join(probeErr, release())
		case errors.Is(err, context.DeadlineExceeded):
			held = true
		default:
			probeErr = errors.Join(probeErr, err)
		}
		return stat(path)
	}
	step := func(name string, change func() ([]string, error)) {
		t.Helper()
		held, free = false, false
		if _, err := change(); err == nil {
			t.Fatalf("%s succeeded", name)
		}
		if !held || free || probeErr != nil {
			t.Fatalf("%s did not hold the lock while it worked: held=%v free=%v %v", name, held, free, probeErr)
		}
		assertLockFree(t, e, name)
	}
	step("install refused by the manager", func() ([]string, error) {
		return e.Install(map[string]string{"A": "1"}, refusingManager{})
	})
	step("remove refused by the manager", func() ([]string, error) { return e.Remove(refusingManager{}) })
	if err := os.MkdirAll(e.RecordPath(), 0o755); err != nil { // the record cannot be written
		t.Fatal(err)
	}
	step("install that could not record", func() ([]string, error) { return e.Install(map[string]string{"A": "1"}, nil) })
	step("decline that could not record", func() ([]string, error) { return e.Decline(nil) })
}

// Decline reports the record when it replaced it (its values were unset), and nothing when the record
// already said declined, so the hook does not claim "nothing changed" after unsetting values.
func TestDeclineReportsTheRecordOnlyWhenItChangedIt(t *testing.T) {
	e := rootEnv(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(e.RecordPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	// The files are gone; the record still lists a value.
	stale := `{"schema":"` + RecordSchema + `","files":[],"values":{"A":"1"}}`
	if err := os.WriteFile(e.RecordPath(), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &fakeManager{}
	removed, err := e.Decline(m)
	if err != nil || len(removed) != 1 || removed[0] != e.RecordPath() || len(m.unset) != 1 || m.unset[0] != "A" {
		t.Fatalf("decline of a stale record: removed %v unset %v %v", removed, m.unset, err)
	}
	if removed, err := e.Decline(m); err != nil || len(removed) != 0 {
		t.Fatalf("repeat decline: removed %v %v", removed, err)
	}
}

// Decline replaces the record: a reader never sees it missing, which would read as "not a recipe
// machine any more" instead of "declined".
func TestDeclineNeverLeavesTheRecordMissing(t *testing.T) {
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatal(err)
	}
	var missing atomic.Bool
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !e.Exists(e.RecordPath()) {
				missing.Store(true)
			}
		}
	}()
	for range 100 {
		if _, err := e.Install(map[string]string{"A": "1"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Decline(nil); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-done
	if missing.Load() {
		t.Fatal("the record was missing during Decline")
	}
	if record, err := e.ReadRecord(); err != nil || len(record.Values) != 0 {
		t.Fatalf("declined record %+v %v", record, err)
	}
}

// shortBudgets sets the hold budget, one command's cap and the waiter's slack for one test.
func shortBudgets(t *testing.T, budget, commandLimit, slack time.Duration) {
	t.Helper()
	oldBudget, oldCap, oldSlack := holdBudget, commandCap, lockSlack
	holdBudget, commandCap, lockSlack = budget, commandLimit, slack
	t.Cleanup(func() { holdBudget, commandCap, lockSlack = oldBudget, oldCap, oldSlack })
}

// A waiter outlasts every holder: the wait is longer than the budget, in the shipped values too.
func TestTheWaitOutlastsTheHoldBudget(t *testing.T) {
	if lockWait() <= holdBudget || commandCap >= holdBudget {
		t.Fatalf("wait %s, budget %s, command cap %s", lockWait(), holdBudget, commandCap)
	}
}

// slowManager takes `each` per call (stopping early when the budget ends, like the real managers) and
// signals when its first call started, so a test can start a competing change while the lock is held.
type slowManager struct {
	each    time.Duration
	started chan struct{}
}

func (m *slowManager) wait(ctx context.Context) error {
	select {
	case m.started <- struct{}{}:
	default:
	}
	select {
	case <-time.After(m.each):
		return nil
	case <-ctx.Done():
		return errManagerSlow
	}
}
func (m *slowManager) Set(ctx context.Context, _ map[string]string) error { return m.wait(ctx) }
func (m *slowManager) Unset(ctx context.Context, _ []string) error        { return m.wait(ctx) }

// A holder that works at the service manager for much longer than a single command's time (Unset, then
// Set) but inside its budget does not make a competing change give up with "busy": the second change
// waits for it and then succeeds. Fails on a wait that is as short as a manager call (400 ms cap < the 500 ms
// the holder spends there). The budget is large because it also covers the holder's file writes before the
// manager calls (slow fsync on a loaded macOS runner took >100 ms of a 600 ms one and Set ran out of budget);
// the test still takes only the holder's ~500 ms.
func TestAChangeOutwaitsAHolderThatUsesItsWholeBudget(t *testing.T) {
	shortBudgets(t, 5*time.Second, 400*time.Millisecond, 400*time.Millisecond)
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "1", "B": "2"}, nil); err != nil {
		t.Fatal(err)
	}
	slow := &slowManager{each: 250 * time.Millisecond, started: make(chan struct{}, 1)}
	holder := make(chan error, 1)
	go func() { // drops B and sets A: two manager calls, 500 ms in the lock
		_, err := e.Install(map[string]string{"A": "1"}, slow)
		holder <- err
	}()
	<-slow.started
	if _, err := e.Install(map[string]string{"A": "1"}, nil); err != nil {
		t.Fatalf("the competing change did not wait for the holder: %v", err)
	}
	if err := <-holder; err != nil {
		t.Fatalf("holder: %v", err)
	}
}

// A service manager that never answers ends the change inside the budget with the "did not answer in
// time" error (never the values), the record stays written, and the lock is free at once.
func TestAManagerThatNeverAnswersEndsTheChangeInsideTheBudget(t *testing.T) {
	shortBudgets(t, 200*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond)
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "secret-a", "B": "secret-b"}, nil); err != nil {
		t.Fatal(err)
	}
	hang := &slowManager{each: time.Hour, started: make(chan struct{}, 1)}
	changes := map[string]func() ([]string, error){
		"install": func() ([]string, error) { return e.Install(map[string]string{"A": "secret-a"}, hang) },
		"remove":  func() ([]string, error) { return e.Remove(hang) },
		"decline": func() ([]string, error) { return e.Decline(hang) },
	}
	for name, change := range changes {
		start := time.Now()
		_, err := change()
		if !errors.Is(err, errManagerSlow) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: %v", name, err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("%s held the lock %s past a %s budget", name, took, holdBudget)
		}
		assertLockFree(t, e, name)
		if _, err := e.Install(map[string]string{"A": "secret-a", "B": "secret-b"}, nil); err != nil {
			t.Fatalf("%s: the next change: %v", name, err)
		}
	}
}

// One budget covers every manager call of a change: calls after it is spent are not made.
func TestTheBudgetCoversAllManagerCallsOfOneChange(t *testing.T) {
	shortBudgets(t, 200*time.Millisecond, 200*time.Millisecond, 400*time.Millisecond)
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "1", "B": "2"}, nil); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	m := &countingSlowManager{calls: &calls}
	if _, err := e.Install(map[string]string{"A": "1"}, m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("install: %v", err)
	}
	if calls.Load() != 2 { // Unset used the whole budget; Set was still asked and failed at once
		t.Fatalf("manager calls: %d", calls.Load())
	}
}

type countingSlowManager struct{ calls *atomic.Int32 }

func (m *countingSlowManager) Set(ctx context.Context, _ map[string]string) error {
	m.calls.Add(1)
	return budgetSpent(ctx)
}
func (m *countingSlowManager) Unset(ctx context.Context, _ []string) error {
	m.calls.Add(1)
	<-ctx.Done()
	return errManagerSlow
}
