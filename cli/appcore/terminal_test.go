//go:build linux

package appcore

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// streamConn is a live terminal stream. It ends by itself when the shell exits (exit), and otherwise only when this
// side closes it, reporting then what helperTerminalConn reports for a local close: exit 0 and no error.
type streamConn struct {
	ended chan struct{}
	once  sync.Once
}

func newStreamConn() *streamConn { return &streamConn{ended: make(chan struct{})} }

func (c *streamConn) exit()                       { c.once.Do(func() { close(c.ended) }) }
func (c *streamConn) Read([]byte) (int, error)    { <-c.ended; return 0, io.EOF }
func (c *streamConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *streamConn) Close() error                { c.exit(); return nil }
func (c *streamConn) Resize(uint16, uint16) error { return nil }
func (c *streamConn) Wait() (int, error)          { <-c.ended; return 0, nil }

// activeConn is a link that takes the activity frame and counts it with the sizes it was given.
type activeConn struct {
	*streamConn
	activated atomic.Int32
	sizes     chan [2]uint16
}

func (c *activeConn) Activate() error { c.activated.Add(1); return nil }
func (c *activeConn) Resize(rows, cols uint16) error {
	c.sizes <- [2]uint16{cols, rows}
	return nil
}

// Another window (the console) may hold the pty size. Asking for this view's size tells the host, once, that this
// window is the active one; the size it reported stays the view's own, and nothing is sent while there is no link.
func TestTerminalFitTellsTheHostThisWindowIsActiveOnce(t *testing.T) {
	conn := &activeConn{streamConn: newStreamConn(), sizes: make(chan [2]uint16, 4)}
	term := &terminal{wrote: make(chan struct{}, 1), cols: 47, rows: 30}
	core := &Core{terminals: map[string]*terminal{"h": term}}
	if err := core.TerminalFit("h"); err != nil {
		t.Fatal(err)
	}
	term.flush() // no link yet: the request waits
	if conn.activated.Load() != 0 {
		t.Fatal("activity was sent without a link")
	}
	term.mu.Lock()
	term.conn, term.linked = conn, true
	term.mu.Unlock()
	term.flush()
	term.flush()
	if got := conn.activated.Load(); got != 1 {
		t.Fatalf("activity frames = %d, want 1", got)
	}
	if size := <-conn.sizes; size != [2]uint16{47, 30} {
		t.Fatalf("size sent = %v, want the view's 47x30", size)
	}
}

// A network change makes the supervisor redial the live stream so the terminal reattaches at once. That redial closes
// the old link from this side, which the stream reports like a shell that exited 0; the user saw "The session ended
// (exit 0)" with the shell still running, and the terminal never reattached. A shell that really exits still ends it.
func TestTerminalDroppedForANetworkChangeReattachesInsteadOfEnding(t *testing.T) {
	term := &terminal{kick: make(chan struct{}, 1)}
	term.ctx, term.cancel = context.WithCancel(t.Context())
	defer term.cancel()
	before, after := newStreamConn(), newStreamConn()
	redialed := make(chan struct{})
	conn := tunnel.NewObservedReconnectingConn(term.ctx, before, 5, 0, func(context.Context) (tunnel.Conn, error) {
		close(redialed)
		return after, nil
	}, nil, nil, tunnel.TelemetryContext{})
	ended := make(chan bool, 1)
	go func() { e, _ := term.pump(conn); ended <- e }()
	term.reconnectNow() // what NetworkChanged and Reconnect now do
	select {
	case <-redialed:
	case e := <-ended:
		t.Fatalf("a stream dropped for a network change ended the terminal (ended=%v); want it to reattach", e)
	case <-time.After(5 * time.Second):
		t.Fatal("the network change did not redial")
	}
	select {
	case e := <-ended:
		t.Fatalf("the terminal stopped (ended=%v) after reattaching", e)
	case <-time.After(200 * time.Millisecond):
	}
	after.exit()
	select {
	case e := <-ended:
		if !e {
			t.Fatal("a shell that exited did not end the terminal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shell's exit did not end the terminal")
	}
}

// stallingConn is a live stream whose link state the test drives, as helperTerminalConn reports silence.
type stallingConn struct {
	*streamConn
	observer atomic.Pointer[func(bool)]
}

func (c *stallingConn) ObserveLinkState(observer func(bool)) { c.observer.Store(&observer) }

// stall waits for the supervisor to watch the link: it starts doing so on its own goroutine.
func (c *stallingConn) stall(t *testing.T, stalled bool) {
	deadline := time.Now().Add(5 * time.Second)
	for c.observer.Load() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the supervisor never watched the link state")
		}
		time.Sleep(time.Millisecond)
	}
	(*c.observer.Load())(stalled)
}

// A link that goes silent without an error (a NAT mapping or a path that died): under the shared supervisor the app
// says so at once and is attached again when the machine is heard (meanwhile a fresh link is probed, here unavailable,
// and the silent one kept). Revoked access ends it at once instead, as on desktop.
func TestSilentLinkShowsReconnectingAndRecovers(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		t.Run(map[bool]string{false: "recovers", true: "revoked"}[revoked], func(t *testing.T) {
			status, code := http.StatusServiceUnavailable, "unavailable"
			if revoked {
				status, code = http.StatusForbidden, "forbidden"
			}
			c, p := apiCore(t, func(w http.ResponseWriter, r *http.Request) { refuse(w, status, code) })
			term := &terminal{core: c, handle: "t_silent", machineID: "mch_p", machineName: "mac", sessionID: "ts_1",
				kick: make(chan struct{}, 1), cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
			term.ctx, term.cancel = context.WithCancel(c.lifetime)
			defer term.cancel()
			raw := &stallingConn{streamConn: newStreamConn()}
			c.mu.Lock()
			s := c.session
			c.mu.Unlock()
			conn := term.supervised(s, raw)
			defer conn.Close()
			term.link(conn, false, term.currentEpoch()) // as run does
			terminalIs := func(state string) func(map[string]any) bool {
				return func(e map[string]any) bool {
					return e["type"] == "terminal" && e["handle"] == "t_silent" && e["state"] == state
				}
			}
			raw.stall(t, true)
			got := waitEvent(t, &p.eventPlatform, terminalIs("reconnecting"))
			heard, _ := got["lastContact"].(float64)
			if ago := time.Since(time.UnixMilli(int64(heard))); got["message"] != "No reply from mac." ||
				ago < terminalprotocol.StallAfter || ago > terminalprotocol.StallAfter+5*time.Second {
				t.Fatalf("silent link shown as %v", got)
			}
			if !revoked {
				raw.stall(t, false)
				waitEvent(t, &p.eventPlatform, terminalIs("attached"))
				return
			}
			ended := make(chan error, 1)
			go func() { _, err := conn.Wait(); ended <- err }()
			select {
			case err := <-ended:
				if !refused(err) {
					t.Fatalf("revoked access ended the silent link with %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("revoked access kept the terminal on its silent link")
			}
		})
	}
}

// The engine starts a peer on the relay and moves the flow to a direct path seconds later; the path was read once at
// the attach, so a phone on the Mac's Wi-Fi said "Via relay" until something made it reconnect. A change is shown on
// the live link, and never over a stall (a silent link is not shown attached).
func TestAttachedTerminalShowsTheCarrierItMovesTo(t *testing.T) {
	var carrier atomic.Value
	carrier.Store("relay")
	previous := carrierOf
	carrierOf = func(*Core, string) string { return carrier.Load().(string) }
	defer func() { carrierOf = previous }()
	c, p := apiCore(t, func(w http.ResponseWriter, r *http.Request) { refuse(w, http.StatusServiceUnavailable, "unavailable") })
	term := &terminal{core: c, handle: "t_path", machineID: "mch_p", machineName: "mac", sessionID: "ts_1",
		kick: make(chan struct{}, 1), cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
	term.ctx, term.cancel = context.WithCancel(c.lifetime)
	defer term.cancel()
	raw := &stallingConn{streamConn: newStreamConn()}
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	conn := term.supervised(s, raw)
	defer conn.Close()
	shown := func(path string) func(map[string]any) bool {
		return func(e map[string]any) bool {
			return e["type"] == "terminal" && e["handle"] == "t_path" && e["state"] == "attached" && e["path"] == path
		}
	}
	term.link(conn, false, term.currentEpoch())
	waitEvent(t, &p.eventPlatform, shown("relay"))
	carrier.Store("direct")
	term.refreshPath()
	waitEvent(t, &p.eventPlatform, shown("direct"))

	raw.stall(t, true)
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["handle"] == "t_path" && e["state"] == "reconnecting" })
	carrier.Store("relay")
	term.refreshPath()
	quiet := time.After(200 * time.Millisecond)
	for {
		select {
		case e := <-p.events:
			if e["handle"] == "t_path" && e["state"] == "attached" {
				t.Fatalf("a stalled link was shown as %v", e)
			}
		case <-quiet:
			return
		}
	}
}

// A terminal whose attach was refused shows "Connection lost" with Reconnect; the tap must make a real attempt.
func TestFailedTerminalTriesAgainOnReconnect(t *testing.T) {
	var asked atomic.Int32
	c, p := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		refuse(w, http.StatusForbidden, "forbidden")
	})
	term := &terminal{core: c, handle: "t_refused", machineID: "mch_p", machineName: "mac", sessionID: "ts_1", kick: make(chan struct{}, 1),
		cols: 80, rows: 24, queue: resolver.NewTerminalInputQueue(256)}
	term.ctx, term.cancel = context.WithCancel(c.lifetime)
	c.mu.Lock()
	c.terminals[term.handle] = term
	s := c.session
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { term.run(s); close(done) }()
	defer func() { term.cancel(); <-done }()
	failed := func(e map[string]any) bool {
		return e["type"] == "terminal" && e["handle"] == "t_refused" && e["state"] == "failed"
	}
	waitEvent(t, &p.eventPlatform, failed)
	before := asked.Load()
	call(t, c, "terminal.reconnect", `{"handle":"t_refused"}`)
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool {
		return e["type"] == "terminal" && e["handle"] == "t_refused" && e["state"] == "reconnecting"
	})
	waitEvent(t, &p.eventPlatform, failed)
	if asked.Load() == before {
		t.Fatal("Reconnect on a failed terminal did not ask the server again")
	}
}

// blockedConn is a link whose sends wait, as helperTerminalConn's do once 256 inputs are unacked or the socket is dead.
type blockedConn struct {
	*streamConn
	release chan struct{}
	wrote   chan []byte
}

func (c *blockedConn) Write(p []byte) (int, error) {
	<-c.release
	c.wrote <- append([]byte(nil), p...)
	return len(p), nil
}

// Kotlin calls TerminalWrite on the UI thread: a silent link must not block it once the input queue fills, and a link
// made late (after a newer drop) must not take input again while the supervisor redials.
func TestInputNeverWaitsOnTheLinkAndALateLinkStaysDropped(t *testing.T) {
	c := testCore(t)
	term := &terminal{core: c, handle: "t_slow", kick: make(chan struct{}, 1), wrote: make(chan struct{}, 1), cols: 80, rows: 24}
	term.ctx, term.cancel = context.WithCancel(t.Context())
	defer term.cancel()
	c.mu.Lock()
	c.terminals[term.handle] = term
	c.mu.Unlock()
	go term.writeLoop()
	link := &blockedConn{streamConn: newStreamConn(), release: make(chan struct{}), wrote: make(chan []byte, 4)}
	term.link(link, false, term.currentEpoch())
	returned := make(chan struct{})
	go func() {
		for _, key := range []string{"a", "b", "c"} {
			if err := c.TerminalWrite("t_slow", []byte(key)); err != nil {
				t.Error(err)
			}
		}
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("typing waited on a link whose sends are blocked")
	}
	close(link.release)
	var got string
	for got != "abc" {
		select {
		case b := <-link.wrote:
			got += string(b)
		case <-time.After(5 * time.Second):
			t.Fatalf("sent %q, want abc in order", got)
		}
	}

	epoch := term.currentEpoch()
	term.dropped("The connection dropped.")
	term.link(newStreamConn(), true, epoch) // the link the supervisor had made before that drop
	term.mu.Lock()
	linked := term.linked
	term.mu.Unlock()
	if linked {
		t.Fatal("a link made before the latest drop took the terminal back")
	}
	shown := false
	term.whileLinked(func() { shown = true }) // a stall of the dropped link clearing
	if shown {
		t.Fatal("a stall cleared after a drop showed the terminal attached")
	}
}

// A network move while the supervisor was dialing (after an earlier move) was lost: Redial had no link to close, and
// the link that dial made, maybe on the network just left, was kept. It is redialed once that dial is done.
func TestAMoveDuringARedialRedialsAgain(t *testing.T) {
	term := &terminal{core: testCore(t), handle: "t_move", machineName: "mac", kick: make(chan struct{}, 1),
		wrote: make(chan struct{}, 1)}
	term.ctx, term.cancel = context.WithCancel(t.Context())
	defer term.cancel()
	gate := make(chan struct{})
	var dials atomic.Int32
	conn := term.supervisedBy(newStreamConn(), func(ctx context.Context) (tunnel.Conn, bool, error) {
		if dials.Add(1) == 1 {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
		}
		return newStreamConn(), true, nil
	})
	go term.pump(conn)
	until := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	term.reconnectNow() // the first move: the live link is redialed
	until("the first move did not redial", func() bool { return dials.Load() == 1 })
	term.reconnectNow() // the second, while that dial is still out
	until("the second move was not kept", func() bool {
		term.redialMu.Lock()
		defer term.redialMu.Unlock()
		return term.redialAgain
	})
	close(gate)
	until("the link dialed during the second move was kept", func() bool { return dials.Load() == 2 })
}

// Android reports every capability change (signal, bandwidth, validation) and the app reads the network again on each
// return to the foreground. Only a move to another network may drop live terminals; otherwise every one of them
// would reattach for nothing and show "The connection dropped.".
func TestOnlyAMoveToAnotherNetworkReconnectsTerminals(t *testing.T) {
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", &eventPlatform{events: make(chan map[string]any, 64)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	term := &terminal{kick: make(chan struct{}, 1)}
	term.ctx, term.cancel = context.WithCancel(t.Context()) // Close stops every terminal
	c.mu.Lock()
	c.terminals["t_live"] = term
	c.mu.Unlock()
	kicked := func() bool {
		select {
		case <-term.kick:
			return true
		case <-time.After(time.Second):
			return false
		}
	}
	steps := []struct {
		what, dns, iface string
		network          int64
		reconnect        bool
	}{
		{"the first network", "192.0.2.1", "wlan0", 100, true},
		{"the same network again (back in the foreground)", "192.0.2.1", "wlan0", 100, false},
		{"new DNS servers on the same network", "192.0.2.2", "wlan0", 100, false},
		{"Wi-Fi to mobile data", "192.0.2.2", "rmnet0", 200, true},
		{"another Wi-Fi", "192.0.2.3", "wlan0", 300, true},
		{"no network", "192.0.2.3", "", 0, true},
		{"the network back", "192.0.2.3", "wlan0", 300, true},
	}
	for _, step := range steps {
		c.NetworkChanged(step.dns, "", step.iface, step.network)
		if got := kicked(); got != step.reconnect {
			t.Fatalf("%s: terminals reconnected = %v, want %v", step.what, got, step.reconnect)
		}
	}
}

// A kick for a changed network that only ends a wait says nothing about the next one: the person's Reconnect is theirs.
func TestAnEndedWaitForgetsTheChangedNetwork(t *testing.T) {
	term := &terminal{ctx: t.Context(), kick: make(chan struct{}, 1)}
	core := &Core{terminals: map[string]*terminal{"h": term}}
	core.TerminalReconnectAll()
	if !term.moved.Load() || !term.wait(time.Minute) || term.moved.Load() {
		t.Fatal("the changed network is still noted after the wait it ended")
	}
}
