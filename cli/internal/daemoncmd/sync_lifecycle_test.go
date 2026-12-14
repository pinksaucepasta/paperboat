package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestTerminalCoordinatorFailureWaitsForRuntimeCleanup(t *testing.T) {
	failure := errors.New("authorization revoked")
	cleanup := errors.New("cleanup failed")
	failures := make(chan error, 1)
	failures <- failure
	cleaned := false
	err := runWithCoordinatorFailure(t.Context(), failures, func(ctx context.Context) error {
		<-ctx.Done()
		cleaned = true
		return errors.Join(context.Canceled, cleanup)
	})
	if !cleaned || !errors.Is(err, failure) || !errors.Is(err, cleanup) {
		t.Fatalf("cleaned=%v err=%v", cleaned, err)
	}
}
func TestRuntimeFailurePropagatesWithoutCoordinatorFailure(t *testing.T) {
	expected := errors.New("runtime failed")
	if err := runWithCoordinatorFailure(t.Context(), nil, func(context.Context) error { return expected }); !errors.Is(err, expected) {
		t.Fatal(err)
	}
}

// Stopping the daemon cancels its components; one that reports only that cancellation is not a failed cleanup.
func TestShutdownCleanupIgnoresOnlyItsOwnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	result := errors.New("serve failed")
	if err := shutdownCleanupFailure(ctx, result, context.Canceled); !errors.Is(err, result) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a live daemon's canceled cleanup was dropped: %v", err)
	}
	cancel()
	if err := shutdownCleanupFailure(ctx, nil, fmt.Errorf("close: %w", context.Canceled)); err != nil {
		t.Fatalf("shutdown cancellation became a failure: %v", err)
	}
	if err := shutdownCleanupFailure(ctx, result, context.Canceled); err != result {
		t.Fatalf("the serve failure was lost: %v", err)
	}
	cleanup := errors.New("cleanup failed")
	if err := shutdownCleanupFailure(ctx, nil, errors.Join(context.Canceled, cleanup)); !errors.Is(err, cleanup) {
		t.Fatalf("a real cleanup failure beside the cancellation was hidden: %v", err)
	}
}
