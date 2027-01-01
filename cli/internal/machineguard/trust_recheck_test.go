//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"testing"
)

// A root approved outside pb trust (Keychain Access, `security`, a device profile) is seen without a restart.
func TestRecheckTrustSeesALaterApproval(t *testing.T) {
	g, _ := certificateGuard(t)
	g.trustReady = false
	previous := trustRoot
	t.Cleanup(func() { trustRoot = previous })
	checks, trusted := 0, false
	trustRoot = func(_ context.Context, cfg Config, _ []byte) error {
		checks++
		if cfg.promptTrust {
			t.Error("a status request asked at the screen")
		}
		if !trusted {
			return errors.New("not trusted")
		}
		return nil
	}
	g.recheckTrust(t.Context())
	if g.trustReady || checks != 1 {
		t.Fatalf("ready=%t checks=%d before the approval", g.trustReady, checks)
	}
	trusted = true
	g.trustMu.Lock() // pb trust waits for a person: a status must not wait with it
	g.recheckTrust(t.Context())
	g.trustMu.Unlock()
	if g.trustReady || checks != 1 {
		t.Fatalf("ready=%t checks=%d while pb trust runs", g.trustReady, checks)
	}
	g.recheckTrust(t.Context())
	g.recheckTrust(t.Context())
	if !g.trustReady || checks != 2 {
		t.Fatalf("ready=%t checks=%d after the approval, want trusted and no further checks", g.trustReady, checks)
	}
}
