//go:build linux

package mobile

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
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

// A network change drops the live stream so the terminal reattaches at once. That drop is this side's close, which
// the stream reports like a shell that exited 0; the user saw "The session ended (exit 0)" with the shell still
// running, and the terminal never reattached. A shell that really exits still ends the terminal.
func TestTerminalDroppedForANetworkChangeReattachesInsteadOfEnding(t *testing.T) {
	pump := func(conn *streamConn, kick bool) bool {
		term := &terminal{kick: make(chan struct{}, 1)}
		term.ctx, term.cancel = context.WithCancel(t.Context())
		defer term.cancel()
		ended := make(chan bool, 1)
		go func() { e, _ := term.pump(conn); ended <- e }()
		if kick {
			term.reconnectNow() // what NetworkChanged and the app's return to the foreground do
		} else {
			conn.exit()
		}
		select {
		case e := <-ended:
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("the stream did not end")
			return false
		}
	}
	if pump(newStreamConn(), true) {
		t.Fatal("a stream dropped for a network change ended the terminal; want it to reattach")
	}
	if !pump(newStreamConn(), false) {
		t.Fatal("a shell that exited did not end the terminal")
	}
}

// A terminal whose attach was refused shows "Connection lost" with Reconnect. The tap must make a real attempt; it
// used to reach a terminal whose loop had already returned, so nothing ever happened.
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
