//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubPolicy replaces the apply and check seams: the policy is intact until the test removes it, and an apply
// restores it unless applyErr is set.
type stubPolicy struct {
	intact   atomic.Bool
	applyErr atomic.Pointer[error]
	applies  atomic.Int32
	checks   atomic.Int32
	applied  chan int // the lease count of each apply
}

func newStubPolicy(t *testing.T) *stubPolicy {
	t.Helper()
	s := &stubPolicy{applied: make(chan int, 16)}
	s.intact.Store(true)
	previousApply, previousIntact := applyPolicy, policyIntact
	applyPolicy = func(_ context.Context, _ Config, leases []*guardedLease) error {
		s.applies.Add(1)
		if err := s.applyErr.Load(); err != nil {
			return *err
		}
		s.intact.Store(true)
		select {
		case s.applied <- len(leases):
		default:
		}
		return nil
	}
	policyIntact = func(context.Context, Config, []*guardedLease) (bool, error) {
		s.checks.Add(1)
		return s.intact.Load(), nil
	}
	t.Cleanup(func() { applyPolicy, policyIntact = previousApply, previousIntact })
	return s
}

func newPolicyGuard(t *testing.T, leases map[string]*guardedLease) *guardServer {
	return &guardServer{
		cfg:          Config{StateDir: t.TempDir(), LoopbackCIDR: "127.100.0.0/16"},
		leases:       leases,
		reserved:     reservations{Names: map[string]string{}},
		rulesApplied: true,
	}
}

// The daemon's apply with nothing pending and the policy in place reads it and reloads nothing.
func TestApplyWithIntactPolicyReloadsNothing(t *testing.T) {
	stub := newStubPolicy(t)
	g := newPolicyGuard(t, map[string]*guardedLease{"127.100.1.4:8080": {ip: "127.100.1.4", port: 8080, uid: "501"}})
	for range 3 {
		if _, err := g.handle(t.Context(), nil, "501", request{Operation: "apply"}); err != nil {
			t.Fatal(err)
		}
	}
	if stub.checks.Load() != 3 || stub.applies.Load() != 0 {
		t.Fatalf("checks=%d applies=%d, want 3 checks and no reload", stub.checks.Load(), stub.applies.Load())
	}
	if status := g.runtimeStatus(""); status.Protection != "" {
		t.Fatalf("intact policy reported %q", status.Protection)
	}
}

// With no lease the installed policy is the fail-closed blocks alone; another program removing them is noticed
// and they are put back by the guard itself, with no apply from a daemon. The watch ends when its context does.
func TestWatchPolicyRestoresRemovedFailClosedBlocks(t *testing.T) {
	stub := newStubPolicy(t)
	previousInterval := policyCheckInterval
	policyCheckInterval = 5 * time.Millisecond
	t.Cleanup(func() { policyCheckInterval = previousInterval })
	g := newPolicyGuard(t, map[string]*guardedLease{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); g.watchPolicy(ctx) }()

	for deadline := time.Now().Add(5 * time.Second); stub.checks.Load() < 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if stub.applies.Load() != 0 || stub.checks.Load() < 2 {
		t.Fatalf("before any removal: checks=%d applies=%d, want checks and no reload", stub.checks.Load(), stub.applies.Load())
	}
	stub.intact.Store(false) // pfctl -F all, nft flush ruleset
	select {
	case leases := <-stub.applied:
		if leases != 0 {
			t.Fatalf("restore installed %d leases, want the fail-closed set (0)", leases)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("removed fail-closed blocks were not restored")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watchPolicy did not stop with its context")
	}
}

// While the policy is missing and cannot be put back, status says so (Ready stays true: clients treat a not-ready
// status as no guard); the first apply that restores it clears it.
func TestRuntimeStatusReportsMissingProtectionUntilRestored(t *testing.T) {
	stub := newStubPolicy(t)
	g := newPolicyGuard(t, map[string]*guardedLease{"127.100.1.4:8080": {ip: "127.100.1.4", port: 8080, uid: "501"}})
	stub.intact.Store(false)
	failure := errors.New("machine guard could not load the Paperboat PF anchor")
	stub.applyErr.Store(&failure)
	if _, err := g.handle(t.Context(), nil, "501", request{Operation: "apply"}); !errors.Is(err, failure) {
		t.Fatalf("apply with a failing restore = %v, want %v", err, failure)
	}
	status := g.runtimeStatus("")
	if !status.Ready || !strings.Contains(status.Protection, "missing") || !strings.Contains(status.Protection, failure.Error()) {
		t.Fatalf("status while wiped: ready=%v protection=%q, want ready and the missing rules named", status.Ready, status.Protection)
	}
	stub.applyErr.Store(nil)
	if _, err := g.handle(t.Context(), nil, "501", request{Operation: "apply"}); err != nil {
		t.Fatal(err)
	}
	if status := g.runtimeStatus(""); status.Protection != "" {
		t.Fatalf("status after restore: protection=%q, want empty", status.Protection)
	}
}

// A lease acquired or released since the last apply is installed by the watch when no daemon applies, after its
// reservation is persisted (durable before reachable).
func TestWatchPolicyPersistsThenInstallsPendingLeases(t *testing.T) {
	stub := newStubPolicy(t)
	previousInterval := policyCheckInterval
	policyCheckInterval = 2 * time.Millisecond
	t.Cleanup(func() { policyCheckInterval = previousInterval })
	g := newPolicyGuard(t, map[string]*guardedLease{"127.100.1.4:8080": {ip: "127.100.1.4", port: 8080, uid: "501"}})
	g.reserved.Names["web"] = "127.100.1.4"
	g.policyPending = true
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); g.watchPolicy(ctx) }()
	select {
	case leases := <-stub.applied:
		if leases != 1 {
			t.Fatalf("watch installed %d leases, want 1", leases)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending lease was never installed")
	}
	cancel()
	<-done
	data, err := os.ReadFile(filepath.Join(g.cfg.StateDir, "reservations.json"))
	if err != nil || !strings.Contains(string(data), "127.100.1.4") {
		t.Fatalf("reservations not persisted before the install: %s, %v", data, err)
	}
	if g.policyPending {
		t.Fatal("policy still pending after the watch installed it")
	}
}
