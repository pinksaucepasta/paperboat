//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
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
// The waited child alone never reaches the WAIT_OBJECT_0 branch: its pid is
// gone, so OpenProcess fails with ERROR_INVALID_PARAMETER and the function
// returns false before waiting (uninstall_product_windows.go). The signaled
// child below is killed but deliberately not waited for while this test
// holds a SYNCHRONIZE handle on it, so its pid still opens and the wait
// itself decides: that is the branch a swapped WAIT_OBJECT_0 result breaks.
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

	ping, err := exec.LookPath("ping")
	if err != nil {
		t.Fatalf("covr3win02: ping fixture: %v", err)
	}
	child := exec.Command(ping, "-n", "120", "127.0.0.1")
	if err := child.Start(); err != nil {
		t.Fatalf("covr3win02: start running-child fixture: %v", err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	childPID := uint32(child.Process.Pid)
	if childPID == 0 || childPID == own {
		t.Fatalf("covr3win02: running-child fixture pid %d is not distinct (own %d)", childPID, own)
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, childPID)
	if err != nil {
		t.Fatalf("covr3win02: open running-child fixture pid %d: %v", childPID, err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	running, err = isWindowsProcessRunning(childPID)
	if err != nil || !running {
		t.Fatalf("covr3win02: running child pid %d: running=%t err=%v, want true, nil", childPID, running, err)
	}

	if err := child.Process.Kill(); err != nil {
		t.Fatalf("covr3win02: kill child fixture pid %d: %v", childPID, err)
	}
	// Wait on this test's own handle, never through the product function, and
	// do not reap the child yet: the open handle keeps the exited process
	// object (and its pid) available to the function's own OpenProcess.
	for deadline := time.Now().Add(10 * time.Second); ; {
		result, waitErr := windows.WaitForSingleObject(handle, 100)
		if waitErr != nil {
			t.Fatalf("covr3win02: wait killed child pid %d: %v", childPID, waitErr)
		}
		if result == windows.WAIT_OBJECT_0 {
			break
		}
		if result != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("covr3win02: wait killed child pid %d returned %d, want signaled or timeout", childPID, result)
		}
		if time.Now().After(deadline) {
			t.Fatalf("covr3win02: child pid %d still not signaled 10s after kill", childPID)
		}
	}
	running, err = isWindowsProcessRunning(childPID)
	if err != nil || running {
		t.Fatalf("covr3win02: signaled child pid %d: running=%t err=%v, want false, nil", childPID, running, err)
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
