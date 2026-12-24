//go:build linux

package mobile

import (
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// The signed-in session holds one long poll on the server's account events (POST /v1/account/events/wait), as
// Tailscale's client holds one map poll (control/controlclient/map.go): the answer says only which topics moved, and
// the app reads those lists again (the `data.changed` event) instead of polling each list on a timer.
const (
	// waitRequestTimeout is above the 55 s the server holds a wait (machineevents.MaxWait), with room for the round trip.
	waitRequestTimeout = 70 * time.Second
	eventsMinBackoff   = time.Second
	eventsMaxBackoff   = time.Minute
	// eventsEmptyGap follows an answer with nothing in it: whatever the server does, the loop is never a hot one.
	eventsEmptyGap = time.Second
)

// topicKinds is what the app reads again when an account topic moves. stored_files is not waited on: the app's Inbox
// screens read it when opened. The server has no terminals topic; the terminal list changes with a
// machine's state and access, so those say "terminals" too.
// shortcut: the server's wait covers the account's own personal machines only: a teammate's or a team's machine (their
// tunnels, files and access) does not wake it (migration 470 publishes per machine), so the app also reads its
// lists when it comes to the foreground; upgrade when the server's wait follows team machines.
var topicKinds = map[string][]string{
	"inventory":        {"machines", "terminals"},
	"presence":         {"machines"},
	"machine_services": {"machines"},
	"machine_access":   {"machines", "terminals"},
	"previews":         {"tunnels"},
	"preview_routes":   {"tunnels"},
	"tunnels":          {"tunnels"},
	"team_inbox":       {"files"},
	"preferences":      {"preferences"},
}

// errInterrupted ends the wait in flight because the loop must look again (backgrounded, or another workspace).
var errInterrupted = errors.New("account events wait interrupted")

// accountEvents is a session's account long poll. It runs from the session's start to its close.
type accountEvents struct {
	core   *Core
	s      *session
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{} // one token: the app came back, so the loop does not sleep on

	mu      sync.Mutex
	paused  bool                    // the app is in the background
	request context.CancelCauseFunc // the wait in flight, nil between waits
}

// startAccountEvents starts s's loop. A device in the background starts it paused.
func (c *Core) startAccountEvents(s *session) *accountEvents {
	ctx, cancel := context.WithCancel(c.lifetime)
	e := &accountEvents{core: c, s: s, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), paused: c.background.Load()}
	go func() {
		defer close(e.done)
		e.run(ctx)
	}()
	return e
}

// stop ends the loop and waits for it: nothing of it outlives the session. A nil e (a session built without one) is
// fine.
func (e *accountEvents) stop() {
	if e == nil {
		return
	}
	e.cancel()
	<-e.done
}

// setPaused stops the wait while the app is in the background, and on coming back asks for the catch-up call at once.
func (e *accountEvents) setPaused(paused bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	changed := e.paused != paused
	e.paused = paused
	if paused && e.request != nil {
		e.request(errInterrupted)
	}
	e.mu.Unlock()
	if changed && !paused {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

// restart ends the wait in flight after a workspace switch (the session's scope has moved): the loop learns the new
// generations again without announcing them.
func (e *accountEvents) restart() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.request != nil {
		e.request(errInterrupted)
	}
}

// begin opens the next wait, or returns nil while paused. scope is the selection the loop knows: one that has moved
// since (a switch before the wait was registered) ends the wait at once.
func (e *accountEvents) begin(ctx context.Context, scope uint64) (context.Context, func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.paused {
		return nil, nil
	}
	select { // a return that came while the last wait was still ending is served by this one: it must not skip a later sleep
	case <-e.wake:
	default:
	}
	request, cancel := context.WithCancelCause(ctx)
	timed, stopTimer := context.WithTimeout(request, waitRequestTimeout)
	e.request = cancel
	if _, now := e.s.selected(); now != scope {
		cancel(errInterrupted)
	}
	return timed, func() {
		stopTimer()
		cancel(nil)
		e.mu.Lock()
		e.request = nil
		e.mu.Unlock()
	}
}

// sleep waits d, or less when the app comes back; false when the loop must end.
func (e *accountEvents) sleep(ctx context.Context, d time.Duration) bool {
	after := e.core.eventsAfter
	if after == nil {
		after = time.After
	}
	select {
	case <-ctx.Done():
		return false
	case <-after(d):
	case <-e.wake:
	}
	return true
}

// run is the loop. known is what the server last said of each waited topic; nil means "learn them now": the first
// request names every topic at generation 0, the answer is every generation that exists, and none of it is news.
// shortcut: an account with no generation at all is held for the whole wait on that first request, and a change in
// it lands in the learning answer, unannounced; the app has read its lists by then, so upgrade when it matters.
func (e *accountEvents) run(ctx context.Context) {
	var known map[string]int64
	_, scope := e.s.selected()
	var backoff time.Duration
	for ctx.Err() == nil {
		if _, now := e.s.selected(); now != scope {
			known, scope = nil, now
		}
		request, end := e.begin(ctx, scope)
		if request == nil { // in the background: nothing runs until the app is back
			select {
			case <-ctx.Done():
				return
			case <-e.wake:
			}
			continue
		}
		moved, err := e.core.waitAccount(request, e.s, known)
		interrupted := errors.Is(context.Cause(request), errInterrupted)
		end()
		if ctx.Err() != nil {
			return
		}
		if _, now := e.s.selected(); interrupted || now != scope {
			continue // an answer for the old workspace or from before the pause is dropped, not announced
		}
		if err != nil {
			e.core.observe(apiFailure("Paperboat could not follow changes to your account", err))
			if eventsRefused(err) { // no retry cures it: idle until the session ends
				<-ctx.Done()
				return
			}
			backoff = min(max(2*backoff, eventsMinBackoff), eventsMaxBackoff)
			if !e.sleep(ctx, backoff+time.Duration(rand.Int64N(int64(backoff/2)+1))) {
				return
			}
			continue
		}
		backoff = 0
		learning := known == nil
		if learning {
			known = map[string]int64{}
			for topic := range topicKinds {
				known[topic] = 0
			}
		}
		kinds := map[string]bool{}
		for topic, generation := range moved {
			if _, waited := known[topic]; waited {
				known[topic] = generation
				for _, kind := range topicKinds[topic] {
					kinds[kind] = true
				}
			}
		}
		switch {
		case learning:
		case len(kinds) > 0:
			if e.core.signedIn(e.s) { // the answer may land after the session signed out
				e.core.emit("data.changed", map[string]any{"kinds": slices.Sorted(maps.Keys(kinds))})
			}
		case !e.sleep(ctx, eventsEmptyGap):
			return
		}
	}
}

// eventsRefused is an error that retrying cannot cure: this app version is refused, the server refuses the account's
// events (403), or the secure storage no longer holds the sign-in. Network errors, 5xx and 429 are retried with backoff.
func eventsRefused(err error) bool {
	var refused *api.APIError
	return versionFailure("", err) != nil || errors.Is(err, config.ErrSecretNotFound) ||
		errors.As(err, &refused) && refused.Status == http.StatusForbidden
}

// waitAccount is one wait of the account's events, with the credential and client every other call of the core uses
// (unscopedClient: the account's topics are not a workspace's), over an HTTP client with no overall timeout: the
// request's own context bounds it.
func (c *Core) waitAccount(ctx context.Context, s *session, known map[string]int64) (map[string]int64, error) {
	long := *c.http
	long.Timeout = 0
	client, err := c.clientOver(s, &long)
	if err != nil {
		return nil, err
	}
	if known == nil {
		known = map[string]int64{}
		for topic := range topicKinds {
			known[topic] = 0
		}
	}
	return client.WaitAccountEvents(ctx, known)
}

// appForeground is app.foreground {foreground: bool}: the app tells the core when it leaves the screen and when it
// comes back. While it is away the session's long poll is stopped (the phone's radio stays asleep); on coming back the
// loop asks at once, so a change made meanwhile reaches the app as one data.changed.
func (c *Core) appForeground(a arguments) (any, error) {
	foreground, ok := a["foreground"].(bool)
	if !ok {
		return nil, failure("invalid_request", "The app sent a request Paperboat could not read. Update the app.", nil)
	}
	c.background.Store(!foreground)
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s != nil {
		s.events.setPaused(!foreground)
	}
	if foreground { // opening the app asks at once
		c.emitMaintenance()
		go c.askMaintenance(c.lifetime)
	}
	return nil, nil
}
