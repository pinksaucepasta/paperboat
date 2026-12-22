package localdaemon

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// RequestRefresh asks the running inventory for one more refresh soon, for a local change the server
// does not announce (managed SSH became ready after the first refresh). It never blocks.
func (i *Inventory) RequestRefresh() {
	select {
	case i.wake <- struct{}{}:
	default:
	}
}

// Run refreshes once, then coalesces topic moves and local wakes into one bounded debounce.
// Refused event waits refresh immediately; outages keep their existing backoff.
// A pass answers every wake and Refresh that came before it began, and all that come while it runs share the next one:
// a sign-in's start made six passes, one per wake (2026-12-23).
func (i *Inventory) Run(ctx context.Context) error {
	var started time.Time
	var pending <-chan time.Time
	var due, asked time.Time // when the pending pass is due, and its latest wake
	forceReconcile := true
	requested := false
	outages := 0
	failed := false
	timer := time.NewTimer(i.refreshInterval)
	defer timer.Stop()
	schedule := func(delay time.Duration, force bool) {
		forceReconcile = forceReconcile || force
		asked = time.Now()
		next := asked.Add(delay)
		if pending == nil || next.Before(due) {
			due = next
			pending = time.After(delay)
		}
	}
	onWake := func() {
		// Managed SSH finished starting (or the network changed): refresh its local
		// projection even if the server's machine inputs are identical.
		requested = true
		schedule(max(0, requestedRefreshSpacing-time.Since(started)), true)
	}
	onNudge := func() {
		delay := i.eventSpacing
		if i.pendingLocalAccess.Load() {
			delay = max(0, requestedRefreshSpacing-time.Since(started))
		}
		schedule(delay, true)
	}
	onAccess := func() { schedule(min(i.eventSpacing, defaultEventRefreshSpacing), true) }
	onEvent := func() {
		if !i.events.Healthy() {
			requested = true // a refused wait: everything is read again, at once
			schedule(0, true)
			return
		}
		// The stream is back: restart the outage backoff, so a listing that still fails right after the
		// recovery is retried on the interval, not minutes later (F21-01 W stayed unavailable 3m48s).
		if failed && outages > 0 {
			outages = 0
			timer.Reset(i.refreshInterval)
		}
		schedule(i.eventSpacing, false)
	}
	takeWakes := func() {
		for {
			select {
			case <-i.wake:
				onWake()
			case <-i.nudge:
				onNudge()
			case <-i.accessEvents.Changed():
				onAccess()
			case <-i.events.Changed():
				onEvent()
			default:
				return
			}
		}
	}
	// refresh runs one pass; onlyPending skips it when a Refresh already answered every wake it is due for.
	refresh := func(reuse, onlyPending bool, freshness time.Duration) {
		i.mu.Lock()
		defer i.mu.Unlock()
		takeWakes()
		if pending != nil {
			freshness = min(freshness, inventoryProjectionFreshness) // this pass answers a wake too
		}
		pending = nil
		if onlyPending && i.askedPassAt.After(asked) {
			forceReconcile, requested = false, false
			return
		}
		ask := i.takeAsk()
		reuse = reuse && !requested && ask == nil
		started = time.Now()
		err := i.refresh(ctx, reuse, forceReconcile || !reuse, freshness)
		failed = err != nil
		forceReconcile, requested = false, false
		if ask != nil {
			ask.finish(err)
		}
		// While mu is held, so that a Refresh waiting for it begins after these wakes and answers them.
		takeWakes()
	}
	i.restoreCachedMachines()
	refresh(false, false, inventoryProjectionFreshness)
	timer.Reset(i.refreshInterval)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-i.wake:
			onWake()
		case <-i.nudge:
			onNudge()
		case <-i.accessEvents.Changed():
			onAccess()
		case <-i.events.Changed():
			onEvent()
		case <-pending:
			refresh(true, true, inventoryProjectionFreshness)
		case <-timer.C:
			healthy := i.events.Healthy()
			switch {
			case !healthy || failed:
				refresh(false, false, inventoryProjectionFreshness)
			case time.Since(started) >= i.eventFallback:
				refresh(true, false, healthyProjectionFreshness)
			}
			if healthy && !failed {
				outages = 0
			} else {
				outages = min(outages+1, 32)
			}
			timer.Reset(outageRefreshDelay(i.refreshInterval, outages))
		}
	}
}

// refreshAsk is one pass asked for with Refresh, shared by everyone who asks before it begins.
type refreshAsk struct {
	cancel  context.CancelFunc
	done    chan struct{}
	err     error // valid once done is closed
	waiting int
}

func (a *refreshAsk) finish(err error) {
	a.err = err
	a.cancel()
	close(a.done)
}

// takeAsk hands the waiting ask to the pass that is about to begin.
func (i *Inventory) takeAsk() *refreshAsk {
	i.askMu.Lock()
	defer i.askMu.Unlock()
	ask := i.ask
	i.ask = nil
	return ask
}

// Refresh reads everything again and waits for it. The pass begins after the call; it ends early only when everyone
// who asked for it has gone.
func (i *Inventory) Refresh(ctx context.Context) error {
	i.askMu.Lock()
	ask := i.ask
	if ask == nil {
		passCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		ask = &refreshAsk{cancel: cancel, done: make(chan struct{})}
		i.ask = ask
		go func() {
			defer safego.Report()
			i.mu.Lock()
			defer i.mu.Unlock()
			i.askMu.Lock()
			mine := i.ask == ask
			if mine {
				i.ask = nil
			}
			i.askMu.Unlock()
			if !mine {
				return // the loop's own pass answered it, or everyone left
			}
			began := time.Now()
			err := i.refresh(passCtx, false, true, inventoryProjectionFreshness)
			if err == nil {
				i.askedPassAt = began
			}
			ask.finish(err)
		}()
	}
	ask.waiting++
	i.askMu.Unlock()
	select {
	case <-ask.done:
		return ask.err
	case <-ctx.Done():
		i.askMu.Lock()
		defer i.askMu.Unlock()
		if ask.waiting--; ask.waiting == 0 {
			ask.cancel()
			if i.ask == ask {
				i.ask = nil
			}
		}
		return ctx.Err()
	}
}

// WorkspaceChanged applies the workspace `pb switch` saved. The names follow at once from what is held, and the server
// is read again after the answer (a failure then shows in pb status); without a held copy it waits for that read.
func (i *Inventory) WorkspaceChanged(ctx context.Context) error {
	if i.applyWorkspace != nil && i.applyWorkspace(ctx) {
		i.RequestRefresh()
		return nil
	}
	return i.Refresh(ctx)
}
