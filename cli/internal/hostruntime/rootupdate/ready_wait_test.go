package rootupdate

import (
	"context"
	"errors"
	"testing"
	"time"
)

// installed makes h install newVersion and returns the deps of the new binary's start, which confirms it.
func (h *harness) installed() Deps {
	h.t.Helper()
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	return next
}

// Restores the reason half of main 15fc66e584 TestWaitWindowsRuntimeStatusNamesWhatItLastSawAndWhyItStopped for the
// host-ready wait: the rollback that `pb update status` shows says which wait ended it and how long it was.
func TestRollbackReasonNamesWhyTheConfirmationStopped(t *testing.T) {
	for name, test := range map[string]struct {
		ready func() func(context.Context) bool
		want  string
	}{
		"never ready": {func() func(context.Context) bool { return func(context.Context) bool { return false } },
			"the host process did not become ready within 50ms"},
		"stops after ready": {func() func(context.Context) bool {
			calls := 0
			return func(context.Context) bool { calls++; return calls == 1 }
		}, "the host process stopped within 40ms of becoming ready"},
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			next := h.installed()
			if err := New(next).ConfirmOrRollback(context.Background(), test.ready()); !errors.Is(err, ErrRolledBack) {
				t.Fatalf("err = %v", err)
			}
			if last, _ := readLast(); last == nil || last.Result != "rolled_back" || last.Error != test.want {
				t.Fatalf("last = %+v, want error %q", last, test.want)
			}
			h.waitExit()
		})
	}
}

// Restores the cancel half of the same lost test: a cancelled confirmation reads the host once, returns the context
// error and rolls nothing back.
func TestCancelledConfirmationReadsTheHostOnceAndDoesNotRollBack(t *testing.T) {
	h := setup(t, oldVersion)
	next := h.installed()
	next.ReadyLimit = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reads := 0
	err := New(next).ConfirmOrRollback(ctx, func(context.Context) bool { reads++; return false })
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Fatalf("err = %v after %d reads, want the context error after one", err, reads)
	}
	if got := h.read(h.binary); got != "new binary bytes" {
		t.Fatalf("a cancelled confirmation rolled back: %q", got)
	}
}
