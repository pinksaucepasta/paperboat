//go:build linux || darwin

package machineguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Restored from main 15fc66e584 trust_pending_test.go TestPendingTrustKeepsInstalledGuardWithoutRollback: an OS
// trust approval nobody answered keeps the guard. On main the guard's installer kept the installed candidate (no
// stop, no rollback); the guard now starts inside paperboatd with no installer of its own, so pending trust must keep
// Serve serving (TrustReady=false) instead of failing it, which would stop paperboatd's guard.
func TestServeKeepsServingWhileTrustIsPending(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("Serve needs root-owned state directories")
	}
	stubApplyPolicy(t, nil)
	prepared := make(chan struct{})
	previous := prepareGuardCA
	prepareGuardCA = func(_ *guardServer, ctx context.Context) error {
		defer close(prepared)
		return trustPending(ctx, errors.New("The authorization was denied since no user interaction was possible."))
	}
	t.Cleanup(func() { prepareGuardCA = previous })
	root, err := os.MkdirTemp("/tmp", "pbtp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	cfg := Config{StateDir: filepath.Join(root, "state"), Socket: filepath.Join(root, "run", "control.sock")}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg) }()
	defer func() { cancel(); <-done }()
	select {
	case <-prepared:
	case err := <-done:
		t.Fatalf("Serve stopped before its trust step: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the trust step did not run")
	}
	select {
	case err := <-done:
		done <- err // for the deferred wait
		t.Fatalf("pending trust stopped the guard: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	client, err := Connect(context.Background(), cfg.Socket)
	if err != nil {
		t.Fatalf("the guard stopped answering with trust pending: %v", err)
	}
	status, err := client.Status(context.Background())
	client.Close()
	if err != nil || status.TrustReady {
		t.Fatalf("status=%+v err=%v; want an answer with trust not ready", status, err)
	}
}
