package tunnel

import (
	"sync"
	"sync/atomic"
	"time"
)

// Ctrl-C hold (F3-11). A lone Ctrl-C leaves megabytes of output already on its way (compressed 100:1 it fits the
// transport buffers), which the console then paints at a few hundred KB/s long after the program is gone. From the
// moment the key is sent the daemon holds incoming terminal output instead of passing it on, still reading at full
// speed, until the host answers the key (terminal_input_result carries interrupt_through and interrupt_discarded):
//   - discarded: the host dropped this viewer's queued output up to through and sends a screen instead. The held output
//     up to through is dropped; later arrivals up to through are dropped too (they were already in flight). The screen
//     (channel 3) is never held, and what was held before it is dropped: the screen covers it.
//   - not discarded (idle prompt, small backlog, the key was data in raw mode): the held output is released unchanged,
//     nothing repainted, scrollback kept.
//   - no answer within helperHoldTimeout, a refused key, a full hold buffer or the end of the stream: released unchanged.
//
// The hold never waits for the terminal. A slow or paused terminal leaves the read loop waiting to hand a chunk to Read; the key
// must still leave and the answer must still be read, or Ctrl-C takes as long as that chunk takes to paint (X-24: up to 128 KiB,
// 2 s at 64 KiB/s) and never leaves a paused terminal. A new hold takes what such a send has not passed on yet.
//
// Eternal Terminal does the same with its own queues on an interrupt (client filterDroppable, TerminalClient.cpp, flush
// from 64 KiB, WriteBuffer.hpp); here the host decides what was discarded and says so.
// helperHoldTimeout is a variable so tests can shorten it.
var helperHoldTimeout = 3 * time.Second

const helperHoldMaxBytes = 8 << 20

type helperHold struct {
	// order is held by whoever passes output on to Read (read loop, timeout), which keeps it in sequence. It may wait for Read
	// only while no hold is active: startHold, which never takes it, ends such a wait through started.
	order sync.Mutex
	// mu guards the fields below and is never held while waiting.
	mu        sync.Mutex
	active    bool
	ended     bool          // the stream ended: out is about to close, nothing is held any more
	started   chan struct{} // closed by the next startHold
	etx       uint64
	buffered  []helperOutput
	bytes     int
	timer     *time.Timer
	dropBelow atomic.Uint64 // after a discarded answer: output that ends at or before this is dropped on arrival
	readDrop  atomic.Uint64 // the same cut for output already queued for Read: ends at the first queued chunk past it, which the arrivals above never see
}

// endLocked ends the hold and returns what it held.
func (h *helperHold) endLocked() []helperOutput {
	held := h.buffered
	h.active, h.buffered, h.bytes = false, nil, 0
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	return held
}

// deliver passes outputs on to Read in order; false means the connection is done. When a Ctrl-C starts a hold meanwhile,
// what Read has not taken yet goes into it. The caller holds hold.order, so nothing was held after these outputs.
func (c *helperTerminalConn) deliver(outputs ...helperOutput) bool {
	h := &c.hold
	for len(outputs) > 0 {
		h.mu.Lock()
		if h.active {
			h.buffered, h.bytes = append([]helperOutput(nil), outputs...), 0
			for _, output := range outputs {
				h.bytes += len(output.data)
			}
			h.mu.Unlock()
			return true
		}
		if h.started == nil {
			h.started = make(chan struct{})
		}
		started := h.started
		h.mu.Unlock()
		select {
		case c.out <- outputs[0]:
			outputs = outputs[1:]
		case <-started:
		case <-c.done:
			return false
		}
	}
	return true
}

// startHold begins (or extends) the hold for the Ctrl-C that has input sequence etx. It never waits for Read. An earlier
// key's cut stays: what the host discarded for it is still queued for Read or in flight, and the screen covers it.
func (c *helperTerminalConn) startHold(etx uint64) {
	h := &c.hold
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended {
		return
	}
	h.active, h.etx = true, etx
	if h.timer != nil {
		h.timer.Stop()
	}
	h.timer = time.AfterFunc(helperHoldTimeout, func() { c.releaseHold(etx) })
	if h.started != nil {
		close(h.started)
		h.started = nil
	}
}

// routeOutput is where the read loop hands every decoded output: held, dropped or passed on.
func (c *helperTerminalConn) routeOutput(output helperOutput) bool {
	h := &c.hold
	h.order.Lock()
	defer h.order.Unlock()
	screen := output.checkpoint || !output.byteCursor
	h.mu.Lock()
	if output.checkpoint {
		// The host sends in order, so the screen covers all output held: released after it, that output moves the
		// cursor back and the local stream ends the window's output (commitSequence).
		kept := h.buffered[:0]
		h.bytes = 0
		for _, held := range h.buffered {
			if held.checkpoint || !held.byteCursor {
				kept = append(kept, held)
				h.bytes += len(held.data)
			}
		}
		h.buffered = kept
	}
	if limit := h.dropBelow.Load(); limit != 0 && !screen {
		var keep bool
		if output, keep = trimBelow(output, limit); !keep {
			h.mu.Unlock()
			return true
		}
		h.dropBelow.Store(0)
	}
	if h.active {
		// A screen passes at once while Read has room; otherwise it waits in the hold, behind nothing but screens, so the
		// read loop goes on to the host's answer.
		if screen && len(h.buffered) == 0 {
			select {
			case c.out <- output:
				h.mu.Unlock()
				return true
			default:
			}
		}
		if h.bytes+len(output.data) > helperHoldMaxBytes {
			held := append(h.endLocked(), output)
			h.mu.Unlock()
			return c.deliver(held...)
		}
		h.buffered = append(h.buffered, output)
		h.bytes += len(output.data)
		h.mu.Unlock()
		return true
	}
	h.mu.Unlock()
	return c.deliver(output)
}

// trimBelow drops the part of output that ends at or before limit; keep is false when nothing is left.
func trimBelow(output helperOutput, limit uint64) (helperOutput, bool) {
	start := output.endSequence - uint64(len(output.data))
	switch {
	case output.endSequence <= limit:
		return output, false
	case start < limit:
		output.data = output.data[limit-start:]
	}
	return output, true
}

// releaseHold is the timeout: whatever was held goes on unchanged.
func (c *helperTerminalConn) releaseHold(etx uint64) {
	h := &c.hold
	h.order.Lock()
	defer h.order.Unlock()
	h.mu.Lock()
	if !h.active || h.etx != etx {
		h.mu.Unlock()
		return
	}
	held := h.endLocked()
	h.mu.Unlock()
	c.deliver(held...)
}

// flushHold releases what is held when the stream ends: scrollback is never stranded in the hold.
func (c *helperTerminalConn) flushHold() {
	h := &c.hold
	h.order.Lock()
	defer h.order.Unlock()
	h.mu.Lock()
	h.ended = true
	held := h.endLocked()
	h.mu.Unlock()
	c.deliver(held...)
}

// resolveHold is the host's answer to the Ctrl-C with input sequence etx. An answer for another key is ignored.
func (c *helperTerminalConn) resolveHold(etx, through uint64, discarded bool) {
	h := &c.hold
	h.order.Lock()
	defer h.order.Unlock()
	h.mu.Lock()
	if !h.active || h.etx != etx {
		h.mu.Unlock()
		return
	}
	held := h.endLocked()
	if discarded {
		h.dropBelow.Store(through)
		h.readDrop.Store(through)
		kept := held[:0]
		for _, output := range held {
			if output.byteCursor && !output.checkpoint {
				var keep bool
				if output, keep = trimBelow(output, through); !keep {
					continue
				}
				h.dropBelow.Store(0)
			}
			kept = append(kept, output)
		}
		held = kept
	}
	h.mu.Unlock()
	c.deliver(held...)
}

// skipDropped applies a discarded Ctrl-C's cut to output that was already queued for Read when the answer came: a flood
// leaves up to helperOutputQueueDecodedLimit (16 MiB) there, and painting it takes as long as the flood took to print
// (measured X-24: 19 MB for 40 s after Ctrl-C). It takes no lock: hold.order is held while waiting for Read to take from
// the same queue.
func (c *helperTerminalConn) skipDropped(output helperOutput) (helperOutput, bool) {
	limit := c.hold.readDrop.Load()
	if limit == 0 || output.checkpoint || !output.byteCursor {
		return output, true
	}
	kept, ok := trimBelow(output, limit)
	if ok {
		c.hold.readDrop.CompareAndSwap(limit, 0)
	}
	return kept, ok
}
