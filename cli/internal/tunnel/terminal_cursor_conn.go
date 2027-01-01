package tunnel

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// cursorTerminal relays one native terminal attachment and tracks the output
// cursor the local API acknowledges. It never reconnects by itself: a lost link
// returns to the CLI reconnect path.
type cursorTerminal struct {
	*ReconnectingConn
	outputMu     sync.Mutex
	delivered    uint64
	produced     uint64
	boundaries   []outputBoundary
	sequenceSink func(int)
	outputSink   func(int, uint64)
	readMu       sync.Mutex
	writeMu      sync.Mutex
	kick         chan struct{} // input or a size waits for send
	size         atomic.Uint32 // rows<<16 | columns not sent yet; 0 for none
	helper       *helperTerminalConn
	sequence     *atomic.Int64
	observer     atomic.Pointer[func(bool)]
}

func newCursorTerminal(ctx context.Context, helper *helperTerminalConn, sequence *atomic.Int64, sink func(int)) *cursorTerminal {
	ctx = context.WithoutCancel(ctx) // a dial's context may end once it returned; the link ends by Close or its loss
	c := &cursorTerminal{helper: helper, sequence: sequence, sequenceSink: sink, kick: make(chan struct{}, 1)}
	if helper.target != nil {
		c.outputSink = helper.target.OutputSink
	}
	c.ReconnectingConn = NewObservedReconnectingConn(ctx, &cursorTerminalSource{helperTerminalConn: helper, owner: c}, 1, 0, nil, nil, nil, TelemetryContext{}, func(options *reconnectingOptions) {
		options.passive = true
		options.observer = func(event ReconnectEvent) {
			if observer := c.observer.Load(); observer != nil {
				if event == ReconnectStalled {
					(*observer)(true)
				}
				if event == ReconnectResumed || event == ReconnectRecovered {
					(*observer)(false)
				}
			}
		}
	})
	go c.send()
	return c
}

func (c *cursorTerminal) Close() error {
	c.cancel()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.ReconnectingConn.Close()
}

func (c *cursorTerminal) ObserveLinkState(observer func(bool)) { c.observer.Store(&observer) }

// ObserveRecording follows the helper link directly. The link learns its session's REC state from the attach answer, so
// an observer is told at once and every later change reaches it in the order the host sent it, ahead of the output that
// follows it. (Going through the reconnect supervisor made REC arrive after the first output.)
func (c *cursorTerminal) ObserveRecording(observer func(string)) { c.helper.ObserveRecording(observer) }

// Write and Resize never wait for the network. The CLI replaces a silent link and throws away what this one has not
// read from it, so every key is in the queue, which the next link sends, as soon as it is read.
func (c *cursorTerminal) Write(data []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.helper.target.ViewOnly() {
		return 0, ErrTerminalViewOnly
	}
	chunks, err := c.helper.enqueueInput(data, func(done <-chan struct{}, data []byte) (uint64, error) {
		return c.helper.inputQueue.EnqueueMerged(done, data, helperInputChunkBytes)
	})
	if err != nil {
		return 0, err
	}
	c.wake()
	written := 0
	for _, chunk := range chunks {
		written += len(chunk.Data)
	}
	return written, nil
}

func (c *cursorTerminal) Resize(rows, columns uint16) error {
	if c.helper.target.ViewOnly() {
		return ErrTerminalViewOnly
	}
	if rows != 0 && columns != 0 {
		c.size.Store(uint32(rows)<<16 | uint32(columns))
		c.wake()
	}
	return nil
}

func (c *cursorTerminal) wake() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// send gives the link the latest size and the queued input. A failed link is reported by its reader.
func (c *cursorTerminal) send() {
	defer safego.Report()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.helper.done:
			return
		case <-c.kick:
		}
		if size := c.size.Swap(0); size != 0 {
			_ = c.helper.Resize(uint16(size>>16), uint16(size))
		}
		_, _ = c.helper.inputQueue.Owner(c.helper).SendPending()
	}
}

func (c *cursorTerminal) TerminalRuntimeVersion() string { return c.helper.TerminalRuntimeVersion() }
func (c *cursorTerminal) TerminalCompressionTelemetry() TerminalCompressionTelemetry {
	return c.helper.TerminalCompressionTelemetry()
}
