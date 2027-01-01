package tunnel

import (
	"context"
	"io"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// The link that the supervisor makes by itself after a loss takes the window's size and the keys as the first one did,
// though the context of its dial ended with the dial.
func TestALinkMadeAfterALossTakesKeysAndSize(t *testing.T) {
	host, authorizer, _, target := terminalReplayHost(t)
	var wire *execCanaryWire
	attach := func() *cursorTerminal {
		dial, returned := context.WithCancel(t.Context())
		defer returned()
		wire = newExecCanaryWire()
		return newCursorTerminal(dial, attachReplayTerminal(t, host, authorizer, &target, wire), &atomic.Int64{}, func(int) {})
	}
	recovered := make(chan struct{}, 1)
	terminal := NewObservedReconnectingConn(t.Context(), attach(), 3, 10*time.Millisecond, func(context.Context) (Conn, error) { return attach(), nil }, nil, nil, TelemetryContext{}, WithReconnectObserver(func(event ReconnectEvent) {
		if event == ReconnectRecovered {
			recovered <- struct{}{}
		}
	}))
	defer terminal.Close()
	takes := func(columns uint16, width string) {
		t.Helper()
		if err := terminal.Show(true); err != nil {
			t.Fatal(err)
		}
		if err := terminal.Resize(33, columns); err != nil {
			t.Fatal(err)
		}
		if err := terminal.Activate(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond) // keys and size are not ordered with each other
		ask := "stty size\n"
		if runtime.GOOS == "windows" {
			ask = "mode con\r"
		}
		if _, err := io.WriteString(terminal, ask); err != nil {
			t.Fatal(err)
		}
		terminalReadUntil(t, terminal, []byte(width))
	}
	takes(143, "143")
	_ = wire.Close()
	select {
	case <-recovered:
	case <-time.After(10 * time.Second):
		t.Fatal("no new link after the loss")
	}
	takes(167, "167")
}
