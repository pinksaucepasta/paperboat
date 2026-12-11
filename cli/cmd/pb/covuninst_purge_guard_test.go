package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// covUninstGuardPurgeSeam replaces the machine guard purge and records its calls.
func covUninstGuardPurgeSeam(t *testing.T, fail error) (calls *int, got *context.Context) {
	t.Helper()
	calls = new(int)
	got = new(context.Context)
	orig := machineguardPurge
	machineguardPurge = func(ctx context.Context) error {
		(*calls)++
		*got = ctx
		return fail
	}
	t.Cleanup(func() { machineguardPurge = orig })
	return calls, got
}

// A user-mode paperboatd never ran a machine guard, so its purge is skipped entirely.
func TestCovUninstPurgeMachineGuardSkipsInUserMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("user mode is unsupported on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("user mode is never enabled for root")
	}
	// If the skip were deleted, this seam would run and fail the test.
	calls, _ := covUninstGuardPurgeSeam(t, errors.New("machine guard purge must not run in user mode"))
	t.Setenv(usermode.Env, "1")
	if err := purgeMachineGuard(t.Context()); err != nil {
		t.Fatalf("purgeMachineGuard in user mode: %v, want nil (skipped)", err)
	}
	if *calls != 0 {
		t.Fatalf("machine guard purge ran %d times in user mode, want 0", *calls)
	}
}

// Outside user mode the real purge runs, with the caller's context, and its error is the result.
func TestCovUninstPurgeMachineGuardPurgesOutsideUserMode(t *testing.T) {
	failure := errors.New("machine guard trust: ownership conflict")
	calls, got := covUninstGuardPurgeSeam(t, failure)
	t.Setenv(usermode.Env, "")
	ctx := t.Context()
	err := purgeMachineGuard(ctx)
	if !errors.Is(err, failure) {
		t.Fatalf("purgeMachineGuard error = %v, want the purge failure %v", err, failure)
	}
	if *calls != 1 {
		t.Fatalf("machine guard purge ran %d times, want 1", *calls)
	}
	if *got != ctx {
		t.Fatalf("machine guard purge got context %v, want the caller's %v", *got, ctx)
	}
}
