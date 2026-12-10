//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Main 15fc66e584 TestAPrivilegedStepPastItsBoundSaysStillFinishing (install_slow_step_unix_test.go:51). Past the
// outer bound pb kills sudo and stops waiting; the root step it started is still finishing, so the message says so
// instead of "failed" (install_unix.go:144). Cmd.Wait reports the kill (signal: killed) in preference to the
// exec.ErrWaitDelay of the pipe the step's child still held, so a guard on ErrWaitDelay alone never fired.
// Mutation: the guard back to `errors.Is(err, exec.ErrWaitDelay) && stepCtx.Err() != nil` makes the message
// "installing the Paperboat service failed; ..." and this test fails; built with runtimeFailure, StillFinishing is
// false and pb prefixed "Paperboat could not finish" (cmd/pb/command_failure_message.go:205).
func TestAPrivilegedStepPastItsBoundSaysStillFinishing(t *testing.T) {
	_, err := stepPastItsBound(t)
	message := runtimeFailureMessage(err)
	if !strings.Contains(message, "may still be finishing") || strings.Contains(message, "failed") {
		t.Fatalf("a step past its bound said %q (%v)", message, err)
	}
	var failure *CommandFailure
	if !errors.As(err, &failure) || !failure.StillFinishing() {
		t.Fatalf("a step past its bound is not reported as still finishing: %#v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the bound that ended the wait is not among the causes: %v", err)
	}
}
