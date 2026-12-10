package daemoncmd

import (
	"errors"
	"strings"
	"testing"
)

// After a container restart the supervisor may already run while the background daemon does not: pb daemon start
// starts the daemon either way, and not at all when the supervisor failed (main 15fc66e584
// TestDaemonStartAlsoStartsTheBackgroundDaemon).
func TestDaemonStartAlsoStartsTheBackgroundDaemon(t *testing.T) {
	var calls []string
	if err := startSupervisorThenDaemon(func() error { calls = append(calls, "supervisor"); return nil }, func() error { calls = append(calls, "daemon"); return nil }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ","); got != "supervisor,daemon" {
		t.Fatalf("calls = %q", got)
	}
	failure := errors.New("supervisor failed")
	calls = nil
	if err := startSupervisorThenDaemon(func() error { return failure }, func() error { calls = append(calls, "daemon"); return nil }); !errors.Is(err, failure) || len(calls) != 0 {
		t.Fatalf("err = %v, calls = %v", err, calls)
	}
}
