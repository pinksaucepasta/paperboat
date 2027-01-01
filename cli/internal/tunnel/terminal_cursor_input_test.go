package tunnel

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// deadNetwork takes no frame until it is back, and keeps what it then took.
type deadNetwork struct {
	back  chan struct{}
	mu    sync.Mutex
	typed strings.Builder
}

func (n *deadNetwork) ReadMessage(ctx context.Context) (helperMessageType, []byte, error) {
	<-ctx.Done()
	return 0, nil, ctx.Err()
}

func (n *deadNetwork) WriteMessage(_ context.Context, kind helperMessageType, data []byte) error {
	<-n.back
	n.mu.Lock()
	defer n.mu.Unlock()
	if kind == helperBinaryMessage && data[0] == 1 {
		n.typed.Write(data[13:])
	}
	return nil
}

func (n *deadNetwork) Close() error { return nil }

// Keys typed while the network takes nothing are all queued at once, far more of them than the queue has places, and
// all of them go out, in order, when it is back.
func TestKeysTypedIntoADeadNetworkAreAllQueued(t *testing.T) {
	network := &deadNetwork{back: make(chan struct{})}
	helper := newHelperTerminalConn(network, &resolver.TerminalTarget{}, 1)
	helper.streamID = 7
	go helper.writeLoop()
	defer helper.finish(0, nil)
	terminal := newCursorTerminal(t.Context(), helper, &atomic.Int64{}, func(int) {})
	var typed strings.Builder
	done := make(chan error, 1)
	go func() {
		for i := range 2000 {
			key := string("abcdefghij"[i%10])
			if i%500 == 499 {
				key = "\x03"
			}
			typed.WriteString(key)
			if _, err := terminal.Write([]byte(key)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("typing waited for the network")
	}
	close(network.back)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		network.mu.Lock()
		got := network.typed.String()
		network.mu.Unlock()
		if got == typed.String() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d keys went out, %d typed", len(got), typed.Len())
		}
	}
}

// Keys typed after the dial's context ended, as the phone ends it once the dial returned, still go out.
func TestKeysGoOutAfterTheDialsContextEnded(t *testing.T) {
	network := &deadNetwork{back: make(chan struct{})}
	close(network.back)
	helper := newHelperTerminalConn(network, &resolver.TerminalTarget{}, 1)
	helper.streamID = 7
	go helper.writeLoop()
	defer helper.finish(0, nil)
	dial, returned := context.WithCancel(t.Context())
	terminal := newCursorTerminal(dial, helper, &atomic.Int64{}, func(int) {})
	returned()
	time.Sleep(50 * time.Millisecond) // whatever follows the context has seen its end
	if _, err := terminal.Write([]byte("ls")); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		network.mu.Lock()
		got := network.typed.String()
		network.mu.Unlock()
		if got == "ls" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q went out, want the typed keys", got)
		}
	}
}
