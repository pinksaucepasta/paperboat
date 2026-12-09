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

// Every failing change still releases the lock: a refusing service manager, a record that cannot be
// written.
func TestTheLockIsFreeAfterEveryFailedChange(t *testing.T) {
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "1"}, refusingManager{}); err == nil {
		t.Fatal("install with a refusing manager succeeded")
	}
	assertLockFree(t, e, "install refused by the manager")
	if _, err := e.Remove(refusingManager{}); err == nil {
		t.Fatal("remove with a refusing manager succeeded")
	}
	assertLockFree(t, e, "remove refused by the manager")
	if err := os.MkdirAll(e.RecordPath(), 0o755); err != nil { // the record cannot be written
		t.Fatal(err)
	}
	if _, err := e.Install(map[string]string{"A": "1"}, nil); err == nil {
		t.Fatal("install without a record succeeded")
	}
	assertLockFree(t, e, "install that could not record")
	if _, err := e.Decline(nil); err == nil {
		t.Fatal("decline without a record succeeded")
	}
	assertLockFree(t, e, "decline that could not record")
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
