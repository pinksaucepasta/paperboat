//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// covR3win02ExitedChildPID spawns a child that exits immediately, waits for
// it, and returns its pid: a process id that is no longer running.
func covR3win02ExitedChildPID(t *testing.T) uint32 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, "cmd", "/c", "exit", "0")
	if err := child.Start(); err != nil {
		t.Fatalf("covr3win02: start exited-child fixture: %v", err)
	}
	pid := child.Process.Pid
	if err := child.Wait(); err != nil {
		t.Fatalf("covr3win02: wait exited-child fixture pid %d: %v", pid, err)
	}
	return uint32(pid)
}

// isWindowsProcessRunning is the safety fence the expired-helper recovery
// relies on: the test process itself must read as running, and a child that
// has exited (and been waited for) must read as not running, with no error.
func TestCovR3Win02IsWindowsProcessRunningOwnAndExitedProcess(t *testing.T) {
	own := uint32(os.Getpid())
	running, err := isWindowsProcessRunning(own)
	if err != nil || !running {
		t.Fatalf("covr3win02: own pid %d: running=%t err=%v, want true, nil", own, running, err)
	}
	exited := covR3win02ExitedChildPID(t)
	if exited == 0 || exited == own {
		t.Fatalf("covr3win02: exited-child fixture pid %d is not a distinct dead pid (own %d)", exited, own)
	}
	running, err = isWindowsProcessRunning(exited)
	if err != nil || running {
		t.Fatalf("covr3win02: exited pid %d: running=%t err=%v, want false, nil", exited, running, err)
	}
}

// waitForWindowsProcess gates deletion on the parent actually exiting: a dead
// pid returns nil at once, a live pid past its deadline is
// context.DeadlineExceeded, and a live pid under a cancelled context is
// context.Canceled (never the deadline error).
func TestCovR3Win02WaitForWindowsProcessDeadRunningAndCancelled(t *testing.T) {
	future := time.Now().UTC().Add(time.Minute)
	exited := covR3win02ExitedChildPID(t)
	if err := waitForWindowsProcess(context.Background(), exited, future); err != nil {
		t.Fatalf("covr3win02: exited pid %d with future deadline: err=%v, want nil", exited, err)
	}

	own := uint32(os.Getpid())
	past := time.Now().UTC().Add(-time.Minute)
	if err := waitForWindowsProcess(context.Background(), own, past); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("covr3win02: running pid %d with past deadline: err=%v, want context.DeadlineExceeded", own, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := waitForWindowsProcess(ctx, own, future)
	if !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("covr3win02: running pid %d with cancelled context: err=%v, want context.Canceled only", own, err)
	}
}
