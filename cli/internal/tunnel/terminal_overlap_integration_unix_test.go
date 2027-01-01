//go:build darwin || linux

package tunnel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// gapWire is a link whose input waits while the network is away, and which tells the test about its attach.
type gapWire struct {
	*execCanaryWire
	mu       sync.Mutex
	away     bool
	waiting  [][]byte
	attach   func() // before the attach at the live boundary is sent
	attached func() // before the client reads the answer to its attach
}

func (w *gapWire) WriteMessage(ctx context.Context, kind helperMessageType, data []byte) error {
	if w.attach != nil && bytes.Contains(data, []byte(`"at_live_boundary":true`)) {
		w.attach()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.away {
		if kind == helperBinaryMessage && data[0] == 1 {
			w.waiting = append(w.waiting, bytes.Clone(data))
		}
		return nil
	}
	return w.execCanaryWire.WriteMessage(ctx, kind, data)
}

func (w *gapWire) ReadMessage(ctx context.Context) (helperMessageType, []byte, error) {
	kind, data, err := w.execCanaryWire.ReadMessage(ctx)
	if w.attached != nil && bytes.Contains(data, []byte(`"attachment_lease"`)) {
		w.attached()
	}
	return kind, data, err
}

func (w *gapWire) setAway(away bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.away = away
	for _, data := range w.waiting {
		_ = w.execCanaryWire.WriteMessage(context.Background(), helperBinaryMessage, data)
	}
	w.waiting = nil
}

// The network returns while pb attaches again: the old link's keys arrive when the machine has refused the new attach
// because of missed output, or when it has just accepted it. Either way every key arrives once and in order.
func TestKeysOfAnOverlappingOldLinkArriveOnce(t *testing.T) {
	for _, refused := range []bool{true, false} {
		name := "attach accepted"
		if refused {
			name = "attach refused first"
		}
		t.Run(name, func(t *testing.T) {
			host, authorizer, sessions, target := terminalReplayHost(t)
			old := &gapWire{execCanaryWire: newExecCanaryWire()}
			first := attachReplayTerminal(t, host, authorizer, &target, old)
			// More output than the machine replays, so an attach from the start is refused.
			if _, err := first.Write([]byte("stty -echo; head -c 100000 /dev/zero | tr '\\0' x; printf 'READY_%s\\n' now; exec cat > keys\n")); err != nil {
				t.Fatal(err)
			}
			terminalReadUntil(t, first, []byte("READY_now"))
			settled, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := target.InputQueue.WaitEmpty(settled); err != nil {
				t.Fatal(err)
			}

			old.setAway(true)
			for _, key := range []string{"a\n", "b\n", "c\n"} {
				if _, err := first.Write([]byte(key)); err != nil {
					t.Fatal(err)
				}
			}
			returns := sync.OnceFunc(func() {
				old.setAway(false)
				answered, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				go func() {
					select {
					case <-first.done:
						cancel()
					case <-answered.Done():
					}
				}()
				_ = target.InputQueue.WaitEmpty(answered) // the old link's keys are answered, or it ended
			})
			next, again := target, &gapWire{execCanaryWire: newExecCanaryWire()}
			if refused {
				next.AfterSequence, again.attach = 1, returns
			} else {
				snapshot, err := sessions.Snapshot(target.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				next.AfterSequence, again.attached = int(snapshot.LatestSequence), returns
			}
			second := attachReplayTerminal(t, host, authorizer, &next, again)
			if _, err := second.Write([]byte("d\n")); err != nil {
				t.Fatal(err)
			}
			var got []byte
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline) && !bytes.Contains(got, []byte("d")); time.Sleep(10 * time.Millisecond) {
				got, _ = os.ReadFile(filepath.Join(target.CWD, "keys"))
			}
			if string(got) != "a\nb\nc\nd\n" {
				t.Fatalf("the program got %q", got)
			}
		})
	}
}
