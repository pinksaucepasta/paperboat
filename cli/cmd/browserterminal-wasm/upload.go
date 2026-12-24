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
	// uploadBaseAge is how long the shortest round trip counts as the line's own before it is measured again without
	// a queue (a move to another network makes it longer).
	uploadBaseAge = 30 * time.Second
)

// uploadPace decides how many bytes of an upload are on the way, once a round trip. While no queue shows, the window
// doubles; from then on it is what the machine received in the last round trip, for the line's own delay plus
// uploadQueueTarget. What lies behind the first leg (the edge's congestion control, the stream's window) opens only
// while it is given more than it carries, and delays each larger window by a part of the round trip meanwhile, so on a
// long line half of it more is not a queue yet.
// Prior art: slow start; BBR's window from the delivered rate and its timed probe of the base delay; FAST TCP's target
// for the queue, here in time.
type uploadPace struct {
	window  int64
	queued  bool          // the line shows a queue: the window follows the rate instead of doubling
	base    time.Duration // the line's own round trip
	baseAt  time.Time     // when it was last seen
	probing int           // rounds left of measuring base again
	resume  int64         // the window to return to after that

	roundEnd int64 // the round ends when the machine has this offset
	roundOff int64 // what the machine had when it began, and when that was
	roundAt  time.Time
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
	p.roundEnd, p.roundOff, p.roundAt = offset, offset, time.Time{}
	p.total, p.trips, p.full, p.sent = 0, 0, false, nil
}

func (p *uploadPace) sending(end int64, now time.Time) {
	if p.roundAt.IsZero() {
		p.roundAt = now
	}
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
		// A round empties the queue, one measures the line, one fills it again. Half of what the line itself holds is
		// enough for that (BBRv3's ProbeRTT); emptying the line would mean a burst of all of it afterwards.
		half := int64(float64(p.window) * float64(p.base) / float64(p.base+uploadQueueTarget) / 2)
		p.probing, p.resume, p.window = 3, p.window, max(half, uploadFrameBytes)
	}
	if steady && p.probing == 0 && p.full {
		if rtt > p.base+max(uploadQueueTarget, p.base/2) {
			p.queued = true
		} else if rtt <= p.base+uploadQueueTarget/4 {
			p.queued = false
		}
		next := 2 * p.window
		if p.queued {
			rate := float64(offset-p.roundOff) / float64(max(now.Sub(p.roundAt), time.Millisecond))
			next = int64(rate * float64(p.base+uploadQueueTarget))
		}
		p.window = min(max(next, uploadWindowMin), 2*p.window, uploadWindowMax)
	}
	p.roundOff, p.roundAt = offset, now
	p.roundEnd, p.total, p.trips, p.full = sent, 0, 0, false
}
