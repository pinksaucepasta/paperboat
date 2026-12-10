//go:build !windows

package systemenv

import (
	"errors"
	"syscall"
	"testing"
	"time"
)

// A FIFO at the pending path counts as no pending names and is replaced: a root process never blocks
// opening it.
func TestAPendingPathThatIsNotAFileIsNone(t *testing.T) {
	e := rootEnv(t.TempDir())
	if _, err := e.Install(map[string]string{"A": "1"}, &fakeManager{}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(e.PendingPath(), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &failingUnset{fails: 1}
	done := make(chan error, 1)
	go func() { _, err := e.Remove(m); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, errManagerSlow) {
			t.Fatalf("remove %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remove blocked on a FIFO at the pending path")
	}
	assertPending(t, e, "A", "never-a-value")
}
