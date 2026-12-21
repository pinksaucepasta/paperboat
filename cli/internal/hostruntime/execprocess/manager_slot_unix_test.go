//go:build darwin || linux

package execprocess

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A client that starts its next command as soon as Wait returns must find the slot free: 1,230 of 2,000 such
// starts were refused with ErrCapacity on macOS (TestLoadExecConcurrencyAndChurn, 2026-11-12) because the slot
// was released after the done channel closed. With the manager's lock held, Wait must not return yet.
func TestWaitReturnsOnlyAfterTheSlotIsReleased(t *testing.T) {
	root := t.TempDir()
	manager := testManager(t, root, func(config *Config) { config.MaximumActive = 1; config.MaximumOperations = 16 })
	// The command exits only when the test says so: a command that exited before the test took the lock below
	// had already released its slot, and Wait returning then was right (macOS CI, 2026-12-21).
	gate := filepath.Join(root, "gate")
	execution, _, err := manager.Start(context.Background(), Request{OperationID: "operation_slot_0001", Argv: []string{"/bin/sh", "-c", `while [ ! -e "$1" ]; do sleep 0.01; done`, "sh", gate}, CWD: root})
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan struct{})
	manager.mu.Lock() // the slot cannot be released while the test holds this
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		manager.mu.Unlock()
		t.Fatal(err)
	}
	// The execution records its end before it takes the lock for the slot: from here it is blocked on the test.
	for deadline := time.Now().Add(5 * time.Second); !terminalState(execution.Snapshot().State); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			manager.mu.Unlock()
			t.Fatal("the command never ended")
		}
	}
	go func() {
		_, _ = execution.Wait(context.Background())
		close(returned)
	}()
	select {
	case <-returned:
		manager.mu.Unlock()
		t.Fatal("Wait returned while the slot was still taken: the next start is refused with exec capacity")
	case <-time.After(500 * time.Millisecond):
	}
	manager.mu.Unlock()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait never returned after the slot was released")
	}
}
