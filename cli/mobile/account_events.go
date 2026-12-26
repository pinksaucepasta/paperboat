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
//
// The wait is also what says the phone is online, so it is held while the app is on screen and, off screen, while the
// VPN is on or a file is arriving: then for the inventory alone, which moves when a file waits for this phone. Off screen
// with neither, nothing is held, and the phone says goodbye.
const (
	// waitRequestTimeout is above the 55 s the server holds a wait (machineevents.MaxWait), with room for the round trip.
	waitRequestTimeout = 70 * time.Second
	eventsMinBackoff   = time.Second
	eventsMaxBackoff   = time.Minute
	// eventsEmptyGap follows an answer with nothing in it: whatever the server does, the loop is never a hot one.
	eventsEmptyGap = time.Second
	// goodbyeTimeout bounds the one try to say goodbye; without it the server notices the missing wait by itself.
	goodbyeTimeout = 5 * time.Second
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
	"tunnel_routes":    {"tunnels"},
	"tunnels":          {"tunnels"},
	"team_inbox":       {"files"},
	"preferences":      {"preferences"},
}

// errInterrupted ends the wait in flight because the loop must look again (off screen, back on it, or another workspace).
var errInterrupted = errors.New("account events wait interrupted")

// accountEvents is a session's account long poll. It runs from the session's start to its close.
type accountEvents struct {
	core   *Core
	s      *session
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{} // one token: the app or the VPN changed, so the loop does not sleep on

	mu        sync.Mutex
	request   context.CancelCauseFunc // the wait in flight, nil between waits
	filesOnly bool                    // the wait in flight began off screen
}

// presence is whether the app is on screen, and whether the phone is to be online: on screen, its VPN on, or a file
// arriving, which also covers the app a push woke.
func (c *Core) presence() (shown, online bool) {
	if !c.background.Load() {
		return true, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return false, c.vpn != nil || c.session != nil && c.session.receiver.arriving()
}

// startAccountEvents starts s's loop.
func (c *Core) startAccountEvents(s *session) *accountEvents {
	ctx, cancel := context.WithCancel(c.lifetime)
	e := &accountEvents{core: c, s: s, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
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

// changed is called when the app leaves the screen or comes back, and when the VPN starts or stops.
func (e *accountEvents) changed() {
	if e == nil {
		return
	}
	e.mu.Lock()
	// The wait in flight ends when none must be held, and when one for files alone must become the whole one.
	if shown, online := e.core.presence(); e.request != nil && (!online || shown && e.filesOnly) {
		e.request(errInterrupted)
	}
	e.mu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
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

// begin opens the next wait, or returns nil when none must be held. scope is the selection the loop knows: one that has moved
// since (a switch before the wait was registered) ends the wait at once.
func (e *accountEvents) begin(ctx context.Context, scope uint64) (context.Context, func(), bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	select { // a change that came while the last wait was still ending is served by this one: it must not skip a later sleep
	case <-e.wake:
	default:
	}
	shown, online := e.core.presence()
	if !online {
		return nil, nil, false
	}
	e.filesOnly = !shown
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
	}, !shown
}

// sayGoodbye tells the server the phone left, so it reads offline within seconds.
func (c *Core) sayGoodbye(ctx context.Context, s *session) {
	client, err := c.client(s)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, goodbyeTimeout)
	defer cancel()
	_ = client.SetAppDevice(ctx, s.profile.MachineID, api.AppDevice{Offline: true})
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
// request names every topic at generation 0 and the answer is every generation that exists. It is announced like any
// other: a change may have come after the app read its lists and before this answer, which alone would tell of it.
func (e *accountEvents) run(ctx context.Context) {
	var known, files map[string]int64 // files is what the waits off screen know, nil on screen
	_, scope := e.s.selected()
	var backoff time.Duration
	held := false // a wait was sent since the last goodbye
	for ctx.Err() == nil {
		if _, now := e.s.selected(); now != scope {
			known, scope = nil, now
		}
		request, end, filesOnly := e.begin(ctx, scope)
		if request == nil { // off screen with the VPN off: nothing runs until that changes
			if held {
				held = false
				e.core.sayGoodbye(ctx, e.s)
			}
			select {
			case <-ctx.Done():
				return
			case <-e.wake:
			}
			continue
		}
		held = true
		ask := known
		switch {
		case !filesOnly:
			files = nil
		case files == nil:
			files = map[string]int64{"inventory": known["inventory"]}
		}
		if filesOnly {
			ask = files
		}
		moved, err := e.core.waitAccount(request, e.s, ask)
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
		if _, ok := moved["inventory"]; ok { // where a file that waits for this phone shows
			e.s.receiver.nudge()
		}
		if shown, _ := e.core.presence(); !shown {
			// Nothing reads the lists off screen: what moved is asked for again, from known, once the app is back.
			if generation, ok := moved["inventory"]; ok && files != nil {
				files["inventory"] = generation
			}
			if len(moved) == 0 && !e.sleep(ctx, eventsEmptyGap) {
				return
			}
			continue
		}
		if known == nil {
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

// presenceChanged tells the session's loops that the app or the VPN changed (presence).
func (c *Core) presenceChanged() {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s != nil {
		s.events.changed()
		if _, online := c.presence(); online {
			s.receiver.nudge()
		}
	}
}

// appForeground is app.foreground {foreground: bool}: the app tells the core when it leaves the screen and when it
// comes back. While it is away with the VPN off the session's long poll is stopped (the phone's radio stays asleep); on
// coming back the loop asks at once, so a change made meanwhile reaches the app as one data.changed.
func (c *Core) appForeground(a arguments) (any, error) {
	foreground, ok := a["foreground"].(bool)
	if !ok {
		return nil, failure("invalid_request", "The app sent a request Paperboat could not read. Update the app.", nil)
	}
	c.background.Store(!foreground)
	c.presenceChanged()
	if foreground { // opening the app asks at once
		c.emitMaintenance()
		go c.askMaintenance(c.lifetime)
	}
	return nil, nil
}
