//go:build darwin

package machineguard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Restored from main 15fc66e584 purge_darwin_test.go TestPurgeDarwinWaitsForAGuardThatWritesWhileItStops: a guard
// still ending after paperboatd's stop writes its last diagnostics into its state (a test Mac kept one root-owned
// events file after pb uninstall). Purge waits for its state lock, then removes everything. On main the wait was on
// launchd listing the job; the guard has no job now, so the stopping guard holds its state lock instead.
func TestPurgeDarwinWaitsForAGuardThatWritesWhileItStops(t *testing.T) {
	f := newDarwinPurgeFixture(t)
	if err := os.MkdirAll(f.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := lockState(filepath.Join(f.paths.StateDir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		diagnostics := filepath.Join(f.paths.StateDir, "diagnostics")
		err := os.MkdirAll(diagnostics, 0o700)
		if err == nil {
			err = os.WriteFile(filepath.Join(diagnostics, "events.ndjson"), []byte("{}\n"), 0o600)
		}
		stopped <- errors.Join(err, lock.Close())
	}()
	purgeErr := f.purge(t.Context())
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if purgeErr != nil {
		t.Fatalf("purge did not wait for the stopping guard: %v", purgeErr)
	}
	if _, err := os.Lstat(f.paths.StateDir); !os.IsNotExist(err) {
		t.Fatalf("purge removed the state while the guard was still ending: %v", err)
	}
}
