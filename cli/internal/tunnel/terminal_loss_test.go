package tunnel

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// A frame the host refuses ends the link, and both sides record why, with the path, the age and the silence.
func TestALostTerminalLinkIsRecordedOnBothSides(t *testing.T) {
	var mu sync.Mutex
	recorded := map[string][]string{}
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		mu.Lock()
		defer mu.Unlock()
		recorded[f.ErrorType] = f.ErrorChain
	}))
	host, authorizer, _, target := terminalReplayHost(t)
	link := attachReplayTerminal(t, host, authorizer, &target, newExecCanaryWire())
	terminal := newCursorTerminal(t.Context(), link, &atomic.Int64{}, func(int) {})
	done := make(chan struct{})
	go func() {
		defer close(done)
		terminal.reportLoss("machine_record", func() string { return "relay" }, nil)
	}()
	if err := link.message.WriteMessage(t.Context(), helperBinaryMessage, []byte{99}); err != nil {
		t.Fatal(err)
	}
	<-done
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		machine, client := recorded["unsupported_channel"], len(recorded)
		var relay bool
		for reason, chain := range recorded {
			relay = relay || reason != "unsupported_channel" && slices.Contains(chain, "path_relay")
		}
		said := strings.Join(machine, ",")
		mu.Unlock()
		if relay && strings.Contains(said, "up_0s,silent_0s,row_1") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d records, the machine's: %q", client, said)
		}
	}
}

func TestOnlyALostLinkIsRecorded(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(*cursorTerminal)
		want string
	}{
		{"closed by the person", func(c *cursorTerminal) { c.helper.finish(0, nil) }, ""},
		{"ended by the machine with an answer", func(c *cursorTerminal) { c.helper.finish(1, errors.New("no")) }, ""},
		{"lost", func(c *cursorTerminal) { c.helper.finish(1, ErrTransportLost) }, "transport"},
		{"replaced by a newer link", func(c *cursorTerminal) { c.helper.finish(1, ErrHandedOver) }, "handed_over"},
		{"redialed", func(c *cursorTerminal) {
			why := "network_changed"
			c.redialed.Store(&why)
			c.helper.finish(0, nil)
		}, "network_changed"},
		{"silent, then closed", func(c *cursorTerminal) {
			c.helper.lastMessage.Store(time.Now().Add(-time.Minute).UnixNano())
			c.helper.finish(0, nil)
		}, "no_reply"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ""
			t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { got = f.ErrorType }))
			helper := newHelperTerminalConn(&deadNetwork{back: make(chan struct{})}, &resolver.TerminalTarget{}, 1)
			helper.lastMessage.Store(time.Now().UnixNano())
			terminal := newCursorTerminal(t.Context(), helper, &atomic.Int64{}, func(int) {})
			c.end(terminal)
			terminal.reportLoss(c.name, func() string { return "" }, nil)
			if got != c.want {
				t.Fatalf("recorded %q, want %q", got, c.want)
			}
		})
	}
}
