//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// eventsServer is the account events wait with a script: every request reports its body and is held until the test
// answers it, or the client gives up (cancelled reports that).
type eventsServer struct {
	bodies    chan map[string]int64
	replies   chan eventsReply
	cancelled chan struct{}
	stopped   chan struct{}
	goodbyes  chan string // the bodies of the app's device reports
}

type eventsReply struct {
	status int
	body   string
}

func (s *eventsServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut && r.URL.Path == "/v1/apps/machine_1/device" {
		body, _ := io.ReadAll(r.Body)
		s.goodbyes <- strings.TrimSpace(string(body))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path != "/v1/account/events/wait" || r.URL.Query().Has("workspace") {
		refuse(w, http.StatusBadRequest, "invalid_request")
		return
	}
	var body struct {
		Topics map[string]int64 `json:"topics"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.bodies <- body.Topics
	select {
	case reply := <-s.replies:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, reply.body)
	case <-r.Context().Done():
		select {
		case s.cancelled <- struct{}{}:
		default:
		}
	case <-s.stopped:
	}
}

func (s *eventsServer) reply(status int, body string) { s.replies <- eventsReply{status, body} }

// next is the next request's known generations.
func (s *eventsServer) next(t *testing.T) map[string]int64 {
	t.Helper()
	select {
	case body := <-s.bodies:
		return body
	case <-time.After(10 * time.Second):
		t.Fatal("the core sent no events wait")
		return nil
	}
}

func (s *eventsServer) none(t *testing.T) {
	t.Helper()
	select {
	case body := <-s.bodies:
		t.Fatalf("an events wait %v was sent", body)
	case <-time.After(300 * time.Millisecond):
	}
}

// eventsCore is a signed-in core whose delays are recorded, not slept (delays), with its loop not yet started.
func eventsCore(t *testing.T) (*Core, *apiPlatform, *eventsServer, chan time.Duration) {
	t.Helper()
	s := &eventsServer{bodies: make(chan map[string]int64, 64), replies: make(chan eventsReply, 64), cancelled: make(chan struct{}, 64), stopped: make(chan struct{}), goodbyes: make(chan string, 8)}
	c, p := apiCore(t, s.serve)
	t.Cleanup(func() { close(s.stopped) }) // before the server closes: a held request must not block it
	delays := make(chan time.Duration, 64)
	c.eventsAfter = func(d time.Duration) <-chan time.Time {
		select {
		case delays <- d:
		default:
		}
		done := make(chan time.Time, 1)
		done <- time.Time{}
		return done
	}
	return c, p, s, delays
}

func startEvents(c *Core) *accountEvents {
	c.session.events = c.startAccountEvents(c.session)
	return c.session.events
}

func nextEvent(t *testing.T, p *apiPlatform) map[string]any {
	t.Helper()
	select {
	case event := <-p.events:
		return event
	case <-time.After(10 * time.Second):
		t.Fatal("no event arrived")
		return nil
	}
}

func kindsOf(t *testing.T, event map[string]any) []string {
	t.Helper()
	if event["type"] != "data.changed" {
		t.Fatalf("event = %v; want data.changed", event)
	}
	var kinds []string
	for _, k := range event["kinds"].([]any) {
		kinds = append(kinds, k.(string))
	}
	return kinds
}

// learn answers the first request, which names every waited topic at 0 and gets the current generations back. The
// answer is announced: a change may have come after the app read its lists and before this.
func learn(t *testing.T, s *eventsServer, p *apiPlatform) {
	t.Helper()
	first := s.next(t)
	if len(first) != len(topicKinds) {
		t.Fatalf("first request %v; want every waited topic", first)
	}
	for topic, generation := range first {
		if _, waited := topicKinds[topic]; !waited || generation != 0 {
			t.Fatalf("first request names %s at %d", topic, generation)
		}
	}
	s.reply(200, `{"topics":{"inventory":4,"tunnel_routes":2,"stored_files":9}}`)
	if kinds := kindsOf(t, nextEvent(t, p)); !slices.Equal(kinds, []string{"machines", "terminals", "tunnels"}) {
		t.Fatalf("learned kinds %v; want [machines terminals tunnels]", kinds)
	}
}

func TestAccountEventsFirstAnswerIsAnnouncedThenMovedTopicsEmitOnceMapped(t *testing.T) {
	c, p, s, delays := eventsCore(t)
	startEvents(c)
	learn(t, s, p)

	known := s.next(t)
	if known["inventory"] != 4 || known["tunnel_routes"] != 2 || known["tunnels"] != 0 {
		t.Fatalf("known %v; want the learned generations", known)
	}
	if _, asked := known["stored_files"]; asked {
		t.Fatalf("known %v waits on stored_files, which the app does not read from events", known)
	}
	// Three topics moved at once (and one the app ignores): one event, kinds deduplicated.
	s.reply(200, `{"topics":{"tunnel_routes":3,"tunnels":1,"team_inbox":5,"stored_files":10}}`)
	if kinds := kindsOf(t, nextEvent(t, p)); !slices.Equal(kinds, []string{"files", "tunnels"}) {
		t.Fatalf("kinds %v; want [files tunnels]", kinds)
	}
	if known = s.next(t); known["tunnel_routes"] != 3 || known["tunnels"] != 1 {
		t.Fatalf("known after the move %v", known)
	}
	// Nothing moved (204): it asks again, after the short gap, and says nothing.
	s.reply(204, "")
	if d := <-delays; d != eventsEmptyGap {
		t.Fatalf("gap after an empty answer = %v", d)
	}
	s.next(t)
	s.reply(200, `{"topics":{"inventory":5}}`)
	if kinds := kindsOf(t, nextEvent(t, p)); !slices.Equal(kinds, []string{"machines", "terminals"}) {
		t.Fatalf("inventory kinds %v; want [machines terminals]", kinds)
	}
	s.next(t)
	s.reply(200, `{"topics":{"machine_services":1,"machine_access":2}}`)
	if kinds := kindsOf(t, nextEvent(t, p)); !slices.Equal(kinds, []string{"machines", "terminals"}) {
		t.Fatalf("services and access kinds %v", kinds)
	}
	s.next(t)
	if len(p.events) != 0 {
		t.Fatalf("%d more events", len(p.events))
	}
}

func TestAccountEventsBacksOffOnErrorsAndRecovers(t *testing.T) {
	c, p, s, delays := eventsCore(t)
	startEvents(c)
	wantMin := eventsMinBackoff
	for range 4 {
		s.next(t)
		s.reply(503, `{"error":{"code":"events_unavailable","message":"later"}}`)
		d := <-delays
		if d < wantMin || d > wantMin+wantMin/2 {
			t.Fatalf("delay %v; want [%v, %v]", d, wantMin, wantMin+wantMin/2)
		}
		wantMin *= 2
	}
	s.next(t) // still the learning request: errors teach nothing
	s.reply(200, `{"topics":{"inventory":1}}`)
	nextEvent(t, p) // the first answer is announced
	if known := s.next(t); known["inventory"] != 1 {
		t.Fatalf("known %v", known)
	}
	s.reply(503, `{"error":{"code":"events_unavailable","message":"later"}}`)
	if d := <-delays; d < eventsMinBackoff || d > eventsMinBackoff+eventsMinBackoff/2 {
		t.Fatalf("delay after a success %v; want the first step again", d)
	}
	known := s.next(t)
	if known["inventory"] != 1 || len(p.events) != 0 {
		t.Fatalf("an error must keep what is known and announce nothing: %v, %d events", known, len(p.events))
	}
}

func TestAccountEventsBackoffIsBounded(t *testing.T) {
	c, _, s, delays := eventsCore(t)
	startEvents(c)
	var last time.Duration
	for range 12 {
		s.next(t)
		s.reply(503, `{"error":{"code":"events_unavailable","message":"later"}}`)
		last = <-delays
	}
	if last < eventsMaxBackoff || last > eventsMaxBackoff+eventsMaxBackoff/2 {
		t.Fatalf("delay after many errors %v; want [%v, %v]", last, eventsMaxBackoff, eventsMaxBackoff+eventsMaxBackoff/2)
	}
}

func TestAccountEventsPauseInTheBackgroundAndCatchUpOnReturn(t *testing.T) {
	c, p, s, _ := eventsCore(t)
	startEvents(c)
	learn(t, s, p)
	s.next(t) // held

	call(t, c, "app.foreground", `{"foreground":false}`)
	select {
	case <-s.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the held wait was not ended when the app went to the background")
	}
	s.none(t)

	call(t, c, "app.foreground", `{"foreground":true}`)
	if known := s.next(t); known["inventory"] != 4 { // at once, with what it knew: no relearning
		t.Fatalf("catch-up known %v", known)
	}
	s.reply(200, `{"topics":{"tunnels":1}}`)
	if kinds := kindsOf(t, nextEvent(t, p)); !slices.Equal(kinds, []string{"tunnels"}) {
		t.Fatalf("catch-up kinds %v", kinds)
	}
	if code := callCode(c, "app.foreground", `{}`); code != "invalid_request" {
		t.Fatalf("app.foreground without a flag = %q", code)
	}
}

func TestAccountEventsStartPausedWhenTheAppIsInTheBackground(t *testing.T) {
	c, _, s, _ := eventsCore(t)
	call(t, c, "app.foreground", `{"foreground":false}`)
	startEvents(c)
	s.none(t)
	call(t, c, "app.foreground", `{"foreground":true}`)
	s.next(t)
}

func (s *eventsServer) saidGoodbye(t *testing.T) {
	t.Helper()
	select {
	case body := <-s.goodbyes:
		if body != `{"offline":true}` {
			t.Fatalf("the goodbye is %s", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the phone said no goodbye")
	}
}

// The wait is the phone's presence: off screen with the VPN off it ends and the phone says goodbye; with the VPN on it
// stays, for the inventory alone, and reads nothing until the app is back.
func TestAccountEventsHoldThePhoneOnlineWhileOnScreenOrOnTheVPN(t *testing.T) {
	c, p, s, _ := eventsCore(t)
	startEvents(c)
	learn(t, s, p)
	s.next(t) // held

	call(t, c, "app.foreground", `{"foreground":false}`)
	s.saidGoodbye(t)
	s.none(t)

	vpn := func(on bool) {
		c.mu.Lock()
		if c.vpn = nil; on {
			c.vpn = &vpnStack{}
		}
		c.mu.Unlock()
		c.presenceChanged()
	}
	defer vpn(false)
	vpn(true)
	if known := s.next(t); len(known) != 1 || known["inventory"] != 4 {
		t.Fatalf("off screen on the VPN it waits for %v; want the inventory alone", known)
	}
	s.reply(200, `{"topics":{"inventory":6}}`)
	if known := s.next(t); known["inventory"] != 6 {
		t.Fatalf("known off screen %v", known)
	}
	if len(p.events) != 0 {
		t.Fatalf("the app off screen was told of %v", <-p.events)
	}

	call(t, c, "app.foreground", `{"foreground":true}`)
	if known := s.next(t); len(known) != len(topicKinds) || known["inventory"] != 4 {
		t.Fatalf("back on screen it waits for %v; want every topic from what the app last heard", known)
	}
	call(t, c, "app.foreground", `{"foreground":false}`) // on the VPN: no goodbye
	vpn(false)                                           // and now the VPN goes off too
	s.saidGoodbye(t)
	s.none(t)
	if len(s.goodbyes) != 0 {
		t.Fatal("a second goodbye")
	}
}

func TestAccountEventsRestartForAnotherWorkspaceLearnsAgain(t *testing.T) {
	c, p, s, _ := eventsCore(t)
	e := startEvents(c)
	learn(t, s, p)
	s.next(t) // held for the old workspace

	e.s.scopeMu.Lock()
	e.s.workspace, e.s.scope = workspace{ID: "ws3", Name: "Workspace 3", Kind: "team"}, c.scopes.Add(1)
	e.s.scopeMu.Unlock()
	e.restart()
	select {
	case <-s.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the held wait was not ended by the workspace switch")
	}
	again := s.next(t)
	for topic, generation := range again {
		if generation != 0 {
			t.Fatalf("after the switch %s is sent at %d; want all learned again from 0", topic, generation)
		}
	}
	s.reply(200, `{"topics":{"inventory":40,"tunnels":7}}`)
	nextEvent(t, p)
	if known := s.next(t); known["inventory"] != 40 || known["tunnels"] != 7 {
		t.Fatalf("known %v; want the new workspace's generations", known)
	}
}

func TestAccountEventsStopLeavesNothingRunning(t *testing.T) {
	c, p, s, _ := eventsCore(t)
	e := startEvents(c)
	learn(t, s, p)
	s.next(t) // held

	stopped := make(chan struct{})
	go func() { c.session.close(); close(stopped) }() // as sign-out and Close end a session
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("closing the session did not wait out the loop")
	}
	select {
	case <-e.done:
	default:
		t.Fatal("the loop is still running after the session closed")
	}
	select {
	case <-s.cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the held wait was not cancelled")
	}
	s.none(t)
	e.stop() // a second stop, and a session without a loop, are fine
	(*accountEvents)(nil).stop()
}

// Errors no retry cures end the loop (it idles until the session closes); a busy server (429) and a failing one (503)
// keep it retrying.
func TestAccountEventsStopRetryingWhatNoRetryCures(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		code         string
		wantUpdate   bool
		wantStopping bool
	}{
		{"app version refused", http.StatusUpgradeRequired, "update_required", true, true},
		{"forbidden", http.StatusForbidden, "device_session_required", false, true},
		{"too many waits", http.StatusTooManyRequests, "account_events_limit", false, false},
		{"server error", http.StatusServiceUnavailable, "events_unavailable", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p, s, delays := eventsCore(t)
			e := startEvents(c)
			s.next(t)
			s.reply(tc.status, `{"error":{"code":"`+tc.code+`","message":"refused"}}`)
			if tc.wantStopping {
				s.none(t)
				select {
				case d := <-delays:
					t.Fatalf("the loop slept %v after a refusal no retry cures", d)
				default:
				}
			} else {
				<-delays
				s.next(t) // asked again
			}
			if tc.wantUpdate {
				if event := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "update" }); event == nil {
					t.Fatal("no update event")
				}
			}
			e.stop() // an idle loop still ends with its session
		})
	}
}

func TestAccountEventsStopWhenTheSignInIsGoneFromSecureStorage(t *testing.T) {
	c, p, s, delays := eventsCore(t)
	p.mu.Lock()
	clear(p.secrets)
	p.mu.Unlock()
	e := startEvents(c)
	s.none(t) // no credential, so no request
	select {
	case d := <-delays:
		t.Fatalf("the loop slept %v instead of stopping", d)
	default:
	}
	e.stop()
}

// An answer that lands after the session signed out announces nothing.
func TestAccountEventsDoNotAnnounceAfterSignOut(t *testing.T) {
	c, p, s, _ := eventsCore(t)
	startEvents(c)
	learn(t, s, p)
	s.next(t) // held
	c.mu.Lock()
	signedOut := c.session
	c.session = nil
	c.mu.Unlock()
	s.reply(200, `{"topics":{"tunnels":1}}`)
	s.next(t) // it asked again: the answer was read, and dropped
	if len(p.events) != 0 {
		t.Fatalf("%d events after sign-out", len(p.events))
	}
	c.mu.Lock()
	c.session = signedOut // so Close ends the loop
	c.mu.Unlock()
}

// The token that says "the app came back" is spent by the wait that serves it: a stale one must not skip a later sleep.
func TestAccountEventsBeginSpendsAStaleWakeToken(t *testing.T) {
	c, _, _, _ := eventsCore(t)
	_, scope := c.session.selected()
	e := &accountEvents{core: c, s: c.session, wake: make(chan struct{}, 1)}
	e.wake <- struct{}{}
	request, end, _ := e.begin(context.Background(), scope)
	if request == nil {
		t.Fatal("begin refused while the app is in front")
	}
	end()
	if len(e.wake) != 0 {
		t.Fatal("the stale wake token is still there: the next sleep would be skipped")
	}
}
