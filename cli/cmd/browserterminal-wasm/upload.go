package main

import (
	"math"
	"time"
)

const (
	uploadFrameBytes = 64 << 10 // one input frame of a file; typing waits for at most this much of it here
	uploadReadBytes  = 1 << 20  // one read of the chosen file

	uploadWindowStart = 512 << 10
	uploadWindowMin   = 256 << 10
	uploadWindowMax   = 16 << 20
	// uploadQueueTarget is the delay an upload may add on the way to the machine. Typing shares that way, so this is
	// also the most a key waits behind it.
	uploadQueueTarget = 100 * time.Millisecond
	// uploadBaseAge is how long the shortest round trip counts as the line's own before it is measured again on an
	// almost empty line (a move to another network makes it longer).
	uploadBaseAge = 30 * time.Second
)

// uploadPace decides how many bytes of an upload are on the way. Once a round trip it moves the window to what the line
// carries in its own delay plus uploadQueueTarget: a short round trip grows it (at most twofold), a queue shrinks it.
// Prior art: FAST TCP's window equation (w = min(2w, w * base/rtt + a)) with the target in time, and BBR's timed probe
// of the base delay.
type uploadPace struct {
	window  int64
	base    time.Duration // the line's own round trip
	baseAt  time.Time     // when it was last seen
	probing int           // rounds left of measuring base again
	resume  int64         // the window to return to after that

	roundEnd int64 // the round ends when the machine has this offset
	fastest  time.Duration
	full     bool // the window held the sender back in this round
	sent     []uploadFrame
}

type uploadFrame struct {
	end int64
	at  time.Time
}

// begin starts a file at offset; what an earlier file of the connection learned about the line stays.
func (p *uploadPace) begin(offset int64) {
	if p.window == 0 {
		p.window = uploadWindowStart
	}
	if p.probing > 0 {
		p.probing, p.window = 0, p.resume
	}
	p.roundEnd, p.fastest, p.full, p.sent = offset, math.MaxInt64, false, nil
}

func (p *uploadPace) sending(end int64, now time.Time) {
	p.sent = append(p.sent, uploadFrame{end, now})
}

// received takes the machine's report of the offset it has; sent is how far the sender is.
func (p *uploadPace) received(offset, sent int64, now time.Time) {
	arrived := 0
	for arrived < len(p.sent) && p.sent[arrived].end <= offset {
		p.fastest = min(p.fastest, max(now.Sub(p.sent[arrived].at), time.Millisecond))
		arrived++
	}
	p.sent = p.sent[arrived:]
	if offset < p.roundEnd || p.fastest == math.MaxInt64 {
		return
	}
	rtt := p.fastest
	switch {
	case p.probing > 0:
		if p.probing--; p.probing == 0 {
			p.base, p.baseAt, p.window = rtt, now, p.resume
		}
	case p.base == 0 || rtt <= p.base:
		p.base, p.baseAt = rtt, now
	case rtt <= p.base+uploadQueueTarget/4:
		p.baseAt = now
	case now.Sub(p.baseAt) > uploadBaseAge:
		p.probing, p.resume, p.window = 2, p.window, uploadWindowMin // one round empties the line, the next measures it
	}
	if p.probing == 0 && p.full {
		next := int64(float64(p.window) * float64(p.base+uploadQueueTarget) / float64(rtt))
		p.window = min(max(next, uploadWindowMin), 2*p.window, uploadWindowMax)
	}
	p.roundEnd, p.fastest, p.full = sent, math.MaxInt64, false
}
