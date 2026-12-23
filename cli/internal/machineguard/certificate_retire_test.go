//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"testing"
)

// Superseded roots are housekeeping on every platform: a keychain or browser database that will not
// let one go must not stop the guard from preparing and trusting the active root.
func TestPreparingTheLocalCAIgnoresAFailureToRetireOldRoots(t *testing.T) {
	previous, previousTrust := retireHistoricalTrust, trustRoot
	t.Cleanup(func() { retireHistoricalTrust, trustRoot = previous, previousTrust })
	retired, trusted := 0, 0
	trustRoot = func(context.Context, Config, []byte) error {
		trusted++
		return nil
	}
	retireHistoricalTrust = func(context.Context, Config, []byte) error {
		retired++
		return errors.New("the keychain refused to remove an old root")
	}
	guard := &guardServer{cfg: Config{StateDir: t.TempDir()}}
	if err := recordDefaultBrowserDomain(guard.cfg.StateDir, testBrowserDomain); err != nil {
		t.Fatal(err)
	}
	if err := guard.prepareLocalCA(t.Context()); err != nil {
		t.Fatalf("a failed retirement stopped the guard: %v", err)
	}
	if retired != 1 || trusted != 1 || !guard.trustReady {
		t.Fatalf("retired=%d trusted=%d ready=%t, want one attempt each and a trusted root", retired, trusted, guard.trustReady)
	}
}
