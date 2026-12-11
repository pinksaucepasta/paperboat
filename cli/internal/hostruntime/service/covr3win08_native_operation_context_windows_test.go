//go:build windows

package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestCovR3Win08WindowsNativeOperationContextRefusesNilAndBounds pins the
// entry guard every WindowsController lifecycle operation relies on: a nil
// context is refused (no context or cancel handed back) instead of silently
// becoming an unbounded Background, and a real context is bounded to 30s,
// follows its parent, and its cancel closes Done.
func TestCovR3Win08WindowsNativeOperationContextRefusesNilAndBounds(t *testing.T) {
	var nilCtx context.Context
	operationCtx, cancel, err := windowsNativeOperationContext(nilCtx)
	if !errors.Is(err, ErrLifecycleInvalid) {
		t.Errorf("nil context: err=%v, want ErrLifecycleInvalid", err)
	}
	if operationCtx != nil || cancel != nil {
		t.Errorf("nil context: ctx=%v cancel=%v, want both nil", operationCtx, cancel)
	}

	operationCtx, cancel, err = windowsNativeOperationContext(context.Background())
	if err != nil {
		t.Fatalf("background context refused: %v", err)
	}
	if operationCtx == nil || cancel == nil {
		t.Fatalf("background context: ctx=%v cancel=%v, want both non-nil", operationCtx, cancel)
	}
	deadline, ok := operationCtx.Deadline()
	if !ok {
		t.Fatal("operation context has no deadline")
	}
	if remaining := time.Until(deadline); remaining <= 25*time.Second || remaining > 30*time.Second {
		t.Errorf("operation context expires in %v, want within (25s, 30s]", remaining)
	}
	cancel()
	select {
	case <-operationCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("cancel() did not close the operation context")
	}
	if !errors.Is(operationCtx.Err(), context.Canceled) {
		t.Errorf("operation context after cancel: err=%v, want context.Canceled", operationCtx.Err())
	}

	parent, parentCancel := context.WithCancel(context.Background())
	childCtx, childCancel, err := windowsNativeOperationContext(parent)
	if err != nil {
		t.Fatalf("parent context refused: %v", err)
	}
	defer childCancel()
	parentCancel()
	select {
	case <-childCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation did not reach the operation context (derived from Background instead?)")
	}
	if !errors.Is(childCtx.Err(), context.Canceled) {
		t.Errorf("operation context after parent cancel: err=%v, want context.Canceled", childCtx.Err())
	}
}

// Inspect and Enable honour their bounded context like Disable: a cancelled context reaches neither the declaration
// nor the SCM and is reported as the cancellation.
func TestCovR3Win08InspectAndEnableHonourCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	path := `C:\ProgramData\Paperboat\services\PaperboatHostd.json`
	if _, err := (WindowsController{}).Inspect(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("Inspect with a cancelled context: err=%v, want context.Canceled", err)
	}
	if err := (WindowsController{}).Enable(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("Enable with a cancelled context: err=%v, want context.Canceled", err)
	}
}
