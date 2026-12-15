//go:build linux || darwin

package machineguard

import (
	"context"
	"testing"
	"time"
)

// realPolicyGuard installs the real policy for one lease and starts the guard's watch at its production interval, so
// a test can remove the policy the way another program does and time the restore.
func realPolicyGuard(t *testing.T, stateDir string, lease *guardedLease) *guardServer {
	t.Helper()
	g := &guardServer{
		cfg:      Config{StateDir: stateDir, LoopbackCIDR: "127.100.0.0/16"},
		leases:   map[string]*guardedLease{"lease": lease},
		reserved: reservations{Names: map[string]string{}},
	}
	g.mu.Lock()
	err := g.applyRules(t.Context())
	var intact bool
	if err == nil {
		// The read-back must be stable: a check right after the apply finds the policy as applied (no reload loop).
		intact, err = policyIntact(t.Context(), g.cfg, g.sortedLeases())
	}
	g.mu.Unlock()
	if err != nil || !intact {
		t.Fatalf("apply: intact=%v err=%v, want the policy in place", intact, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.watchPolicy(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return g
}

// awaitRestore fails unless the guard finds its policy intact again within two check intervals plus slack, and
// returns how long the restore took.
func awaitRestore(t *testing.T, g *guardServer, extra func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	bound := 2*policyCheckInterval + 5*time.Second
	for time.Since(start) < bound {
		time.Sleep(100 * time.Millisecond)
		g.mu.Lock()
		intact, err := policyIntact(t.Context(), g.cfg, g.sortedLeases())
		problem := g.protectionProblem
		g.mu.Unlock()
		if err == nil && intact && problem == "" && (extra == nil || extra()) {
			return time.Since(start)
		}
	}
	t.Fatalf("the removed policy was not restored within %v", bound)
	return 0
}
