package rootupdate

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// P7 review (Windows swap): when both moves fail and the installed path is left empty, the kept previous version
// is put back; before, pending.json was cleared and the machine had no pb at all.
func TestSwapThatLeavesNoBinaryRestoresThePreviousVersion(t *testing.T) {
	h := setup(t, oldVersion)
	original := swapStaged
	t.Cleanup(func() { swapStaged = original })
	swapStaged = func(_, binary, _ string) error {
		_ = os.Remove(binary) // moved aside, then neither the new one nor the old one could be moved in
		return errors.New("the file is locked")
	}
	if _, err := New(h.deps).Now(context.Background()); err == nil {
		t.Fatal("a failed swap reported success")
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("installed binary after a failed swap = %q", got)
	}
	if exists(updatePath(pendingName)) {
		t.Fatal("pending left after the previous version was put back")
	}
}

// If even the previous version cannot be put back, pending.json stays so the next start sees what happened.
func TestSwapThatLeavesNoBinaryKeepsPendingWhenRestoreFails(t *testing.T) {
	h := setup(t, oldVersion)
	original := swapStaged
	t.Cleanup(func() { swapStaged = original })
	swapStaged = func(_, binary, _ string) error {
		_ = os.Remove(binary)
		_ = os.Remove(PreviousBinary())
		return errors.New("the file is locked")
	}
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrRestoreFailed) {
		t.Fatalf("err = %v", err)
	}
	if !exists(updatePath(pendingName)) {
		t.Fatal("pending cleared although the machine has no binary")
	}
}

// P7 review: user mode (or a build with no release source) never acts on update state at start.
func TestEarlyStartAndConfirmDoNothingWhenUnsupported(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.Supported = func() error { return ErrUnsupported }
	for range 3 {
		if err := New(next).EarlyStart(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if got := h.read(h.binary); got != "new binary bytes" || !exists(updatePath(pendingName)) {
		t.Fatalf("unsupported updater acted: binary %q, pending %v", got, exists(updatePath(pendingName)))
	}
}

// Fable D1: BeforeRestart (the machine guard's fail-closed) runs before every restart, update and rollback.
func TestBeforeRestartRunsBeforeEveryRestart(t *testing.T) {
	h := setup(t, oldVersion)
	var mu sync.Mutex
	var calls []string
	h.deps.BeforeRestart = func() { mu.Lock(); calls = append(calls, "guard"); mu.Unlock() }
	restart := h.deps.Restart
	h.deps.Restart = func(ctx context.Context) error {
		mu.Lock()
		calls = append(calls, "restart")
		mu.Unlock()
		return restart(ctx)
	}
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return false }); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 4 || calls[0] != "guard" || calls[1] != "restart" || calls[2] != "guard" || calls[3] != "restart" {
		t.Fatalf("calls = %v", calls)
	}
}

// The state chain check refuses a directory outside root/.
func TestStateChainRefusesAPathOutsideRoot(t *testing.T) {
	_ = setup(t, oldVersion)
	if err := checkStateChain(t.TempDir()); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("err = %v", err)
	}
	if err := checkStateChain(statedir.UpdateDir()); err != nil {
		t.Fatal(err)
	}
}
