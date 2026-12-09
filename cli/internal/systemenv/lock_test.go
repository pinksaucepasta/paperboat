package systemenv

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

func (refusingManager) Set(map[string]string) error { return errors.New("set refused") }
func (refusingManager) Unset([]string) error        { return errors.New("unset refused") }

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
	old := lockWait
	lockWait = 100 * time.Millisecond
	t.Cleanup(func() { lockWait = old })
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
