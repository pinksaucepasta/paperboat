//go:build darwin || linux

package hostruntimecmd

import (
	"testing"
	"time"
)

// stepPastItsBound runs an install whose privileged step is killed at a 100 ms bound while a child it started keeps
// stderr open: a root child outliving its killed sudo (a macOS trust prompt, say).
func stepPastItsBound(t *testing.T) (time.Duration, error) {
	t.Helper()
	executable, source, server := privilegedStepFixture(t)
	fakePrivilegedStep(t, "/bin/sleep 12 & wait") // the grandchild outlives the kill
	boundPrivilegedStep(t, 100*time.Millisecond)
	start := time.Now()
	_, err := installService(t.Context(), executable, source, server)
	return time.Since(start), err
}

// A killed sudo whose root child still holds the stderr pipe must not hang pb: WaitDelay ends the wait.
func TestAPrivilegedStepWhoseChildHoldsStderrStillReturnsAtItsBound(t *testing.T) {
	elapsed, err := stepPastItsBound(t)
	if elapsed > privilegedPipeWaitDelay+3*time.Second {
		t.Fatalf("install waited %v on a pipe the killed step's child still held (%v)", elapsed, err)
	}
	if err == nil {
		t.Fatal("a step killed at its bound reported success")
	}
}
