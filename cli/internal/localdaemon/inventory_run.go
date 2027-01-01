package localdaemon

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// RequestRefresh asks the running inventory to read everything again soon: the network changed. It never blocks.
func (i *Inventory) RequestRefresh() { signal(i.wake) }

// LocalChange asks it to apply what it holds again, for a change on this computer the server has no part in (managed
// SSH became ready, or its setup is tried again). It never blocks.
func (i *Inventory) LocalChange() { signal(i.localWake) }

// serverAnswers ends what only the silent server had made degraded: the change stream is back, and the list is read again
// within half a minute, spread so that all computers do not ask at once.
func (i *Inventory) serverAnswers() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.unheard || !i.events.Healthy() {
		return
	}
	i.unheard = false
	i.captive.Store(false)
	_, _ = i.store.Update(i.clock().UTC(), func(current *localapi.Snapshot) (localapi.Snapshot, error) {
		if current == nil || current.DaemonState != "degraded" {
			return localapi.Snapshot{}, errNothingToPublish
		}
		desired := *current
		desired.DaemonState, desired.Health = "ready", nil
		return desired, nil
	})
}

// Run reads everything once, then coalesces topic moves and local wakes into one bounded debounce; each pass asks the
// server only for what its wakes can have changed (Reads). Refused event waits read everything immediately; outages
// keep their existing backoff. A pass answers every wake and Refresh that came before it began, and all that come while
// it runs share the next one: a sign-in's start made six passes, one per wake.
func (i *Inventory) Run(ctx context.Context) error {
	var started, listed time.Time // when the last pass, and the last one that lists machines, began
	var pending <-chan time.Time
	var due time.Time // when the pending pass is due
	var asked uint64  // the order of its latest wake
	var wanted Reads  // what it reads
	outages := 0
	timer := time.NewTimer(i.refreshInterval)
	defer timer.Stop()
	schedule := func(delay time.Duration, reads Reads) {
		wanted |= reads
		asked = i.order.Add(1)
		next := time.Now().Add(delay)
		if pending == nil || next.Before(due) {
			due = next
			pending = time.After(delay)
		}
	}
	onNudge := func() {
		delay := i.eventSpacing
		if i.pendingLocalAccess.Load() {
			delay = max(0, requestedRefreshSpacing-time.Since(started))
		}
		schedule(delay, applyLocal)
	}
	onEvent := func() {
		if !i.events.Healthy() {
			schedule(0, ReadAll) // a refused wait: everything is read again, at once
			return
		}
		// The stream is back: restart the outage backoff, so a listing that still fails right after the recovery is
		// retried on the interval, not minutes later.
		if i.failed.Load() && outages > 0 {
			outages = 0
			timer.Reset(i.refreshInterval)
		}
		schedule(i.eventSpacing, ReadMachines)
	}
	onWake := func() { schedule(max(0, requestedRefreshSpacing-time.Since(started)), ReadAll) }
	onLocal := func() { schedule(max(0, requestedRefreshSpacing-time.Since(started)), applyLocal) }
	onAccess := func() { schedule(min(i.eventSpacing, defaultEventRefreshSpacing), readAccess) }
	onPresence := func() { schedule(max(i.eventSpacing, presenceSpacing-time.Since(listed)), ReadMachines) }
	onInbox := func() { schedule(min(i.eventSpacing, defaultEventRefreshSpacing), readInbox) }
	onCompletion := func() { schedule(0, readCompletions) }
	takeWakes := func() {
		for {
			select {
			case <-i.wake:
				onWake()
			case <-i.localWake:
				onLocal()
			case <-i.nudge:
				onNudge()
			case <-i.accessEvents.Changed():
				onAccess()
			case <-i.presenceEvents.Changed():
				onPresence()
			case <-i.inboxEvents.Changed():
				onInbox()
			case <-i.events.Changed():
				onEvent()
			case <-i.completionWake:
				onCompletion()
			default:
				return
			}
		}
	}
	// refresh runs one pass for the pending wakes and reads. Without reads it is skipped when a Refresh already
	// answered every wake.
	refresh := func(reads Reads) {
		i.mu.Lock()
		defer i.mu.Unlock()
		takeWakes()
		skip := reads == 0 && (i.askedPassOrder > asked ||
			wanted == readCompletions && i.failed.Load()) // a key press does not hurry an outage's retry
		if wanted != 0 {
			reads = (reads | wanted) &^ onlyIfChanged // this pass answers a wake too
		}
		pending, wanted = nil, 0
		if skip {
			return
		}
		ask := i.takeAsk()
		if ask != nil {
			reads = ReadAll
		}
		started = time.Now()
		if reads&ReadMachines != 0 {
			listed = started
		}
		err := i.refresh(ctx, reads)
		if ask != nil {
			ask.finish(err)
		}
		// While mu is held, so that a Refresh waiting for it begins after these wakes and answers them.
		takeWakes()
	}
	i.restoreCachedMachines()
	refresh(ReadAll)
	timer.Reset(i.refreshInterval)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-i.wake:
			onWake()
		case <-i.localWake:
			onLocal()
		case <-i.nudge:
			onNudge()
		case <-i.accessEvents.Changed():
			onAccess()
		case <-i.presenceEvents.Changed():
			onPresence()
		case <-i.inboxEvents.Changed():
			onInbox()
		case <-i.events.Changed():
			onEvent()
		case <-i.events.Recovered():
			i.serverAnswers()
		case <-i.completionWake:
			onCompletion()
		case <-pending:
			refresh(0)
		case <-timer.C:
			healthy := i.events.Healthy()
			switch {
			case !healthy || i.failed.Load():
				refresh(ReadAll)
			case time.Since(listed) >= i.eventFallback:
				refresh(readFallback)
			case i.accountFailed.Load():
				refresh(readInbox)
			}
			if healthy && !i.failed.Load() && !i.accountFailed.Load() {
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
			began := i.order.Add(1)
			err := i.refresh(passCtx, ReadAll)
			if err == nil {
				i.askedPassOrder = began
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

// WorkspaceChanged applies the workspace `pb switch` saved. Every workspace's machines are held and follow the change
// stream, so the names change without a request, and the pass after the answer only shows a shared name in pb status.
// While changes are not heard that pass reads the server; without a held copy the switch waits for the read.
func (i *Inventory) WorkspaceChanged(ctx context.Context) error {
	if i.applyWorkspace != nil && i.applyWorkspace(ctx) {
		if i.events.Healthy() {
			i.LocalChange()
		} else {
			i.RequestRefresh()
		}
		return nil
	}
	return i.Refresh(ctx)
}
