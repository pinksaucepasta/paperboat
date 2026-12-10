//go:build darwin

package machineguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Restored from main 15fc66e584 purge_darwin_test.go TestPurgeDarwinPreservesResourcesUntilStoppedGuardCustody: purge
// changes nothing (state, socket, proxy, PF anchor) until it holds the stopped guard's locks. The launchd print/stop
// and foreign-plist cases went with the guard's own launch job (the guard runs inside paperboatd); a held state lock
// is how a still-running guard shows itself now.
func TestPurgeDarwinPreservesResourcesUntilStoppedGuardCustody(t *testing.T) {
	for _, kind := range []string{"held-state", "held-lifecycle", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			f := newDarwinPurgeFixture(t)
			if err := os.MkdirAll(f.paths.StateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(f.paths.StateDir, "reservations.json")
			if err := os.WriteFile(record, []byte(`{"ips":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if kind == "held-state" || kind == "held-lifecycle" {
				name := "lock"
				if kind == "held-lifecycle" {
					name = "lifecycle.lock"
				}
				lock, err := lockState(filepath.Join(f.paths.StateDir, name))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if kind == "canceled" {
				cancel()
			}
			if err := f.purge(ctx); err == nil {
				t.Fatal("purge went ahead without the stopped guard's custody")
			}
			for _, path := range []string{record, f.paths.SocketDir} {
				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("%s removed before custody: %v", path, err)
				}
			}
			if f.called("/sbin/pfctl -a "+f.paths.Anchor+" -F all") || f.called("restore-proxy") {
				t.Fatalf("protection changed before custody: %v", f.calls)
			}
		})
	}
}
