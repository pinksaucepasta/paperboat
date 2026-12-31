//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Past the outer bound pb kills sudo and stops waiting while the root step still finishes, so the
// message says so instead of "failed". Cmd.Wait reports the kill rather than exec.ErrWaitDelay.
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
