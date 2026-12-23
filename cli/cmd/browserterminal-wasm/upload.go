package main

import "time"

const (
	uploadFrameBytes = 64 << 10 // one input frame of a file; typing waits for at most this much of it here
	uploadReadBytes  = 1 << 20  // one read of the chosen file

	uploadWindowStart = 128 << 10
	uploadWindowMin   = 128 << 10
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
// It opens the line first: until a queue shows, the window doubles. The edge's own congestion control finds the second
// leg's rate only while it is given more than that leg carries, and smears each larger window over a part of the round
// trip meanwhile, so on a long line half of it more is not a queue yet.
// Prior art: slow start, FAST TCP's window equation (w = min(2w, w * base/rtt + a)) with the target in time, and BBR's timed probe
// of the base delay.
type uploadPace struct {
	window  int64
	opened  bool          // the line has shown a queue: the equation takes over from doubling
	base    time.Duration // the line's own round trip
	baseAt  time.Time     // when it was last seen
	probing int           // rounds left of measuring base again
	resume  int64         // the window to return to after that

	roundEnd int64         // the round ends when the machine has this offset
	total    time.Duration // of the round trips of this round, and how many
	trips    int
	least    time.Duration // the shortest of them
	full     bool          // the window held the sender back in this round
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
		p.probing, p.window = 0, max(p.window, p.resume)
	}
	p.roundEnd, p.total, p.trips, p.full, p.sent = offset, 0, 0, false, nil
}

func (p *uploadPace) sending(end int64, now time.Time) {
	p.sent = append(p.sent, uploadFrame{end, now})
}

// received takes the machine's report of the offset it has; sent is how far the sender is.
func (p *uploadPace) received(offset, sent int64, now time.Time) {
	arrived := 0
	for arrived < len(p.sent) && p.sent[arrived].end <= offset {
		trip := max(now.Sub(p.sent[arrived].at), time.Millisecond)
		if p.trips == 0 || trip < p.least {
			p.least = trip
		}
		p.total += trip
		p.trips++
		arrived++
	}
	p.sent = p.sent[arrived:]
	if offset < p.roundEnd || p.trips == 0 {
		return
	}
	rtt, steady := p.total/time.Duration(p.trips), p.probing == 0
	switch {
	case p.probing > 0:
		if p.probing--; p.probing == 1 {
			p.base, p.baseAt, p.window = rtt, now, p.resume
		}
	case p.base == 0 || p.least <= p.base:
		p.base, p.baseAt = p.least, now
	case rtt <= p.base+uploadQueueTarget/4:
		p.baseAt = now
	case now.Sub(p.baseAt) > uploadBaseAge:
		p.probing, p.resume, p.window = 3, p.window, uploadFrameBytes // a round empties the line, one measures it, one fills it again
	}
	if steady && p.probing == 0 && p.full {
		p.opened = p.opened || rtt > p.base+max(uploadQueueTarget, p.base/2)
		next := 2 * p.window
		if p.opened {
			next = int64(float64(p.window) * float64(p.base+uploadQueueTarget) / float64(rtt))
		}
		p.window = min(max(next, uploadWindowMin), 2*p.window, uploadWindowMax)
	}
	p.roundEnd, p.total, p.trips, p.full = sent, 0, 0, false
}
