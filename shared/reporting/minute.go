package reporting

import "time"

// MinuteCounter is the one per-minute allowance every reporter uses (cli, relay, edge, helper, server): a fixed window
// of one minute that opens at the first item after the last window ended, and a count of what it took. It bounds
// the burst a process sends (the transport queue is sized from these limits); the hourly and per-key limits are
// the FloodGuard's. The caller serialises access.
type MinuteCounter struct {
	start time.Time
	n     uint64
}

// Roll opens a new window when none is open or the last one is a minute old, and reports whether it did (the count
// is then zero). A caller that keeps its own counts under one window zeroes them when Roll returns true.
func (c *MinuteCounter) Roll(now time.Time) bool {
	if c.start.IsZero() || now.Sub(c.start) >= time.Minute {
		c.start, c.n = now, 0
		return true
	}
	return false
}

// Take counts items against limit in the current window and reports whether they fit; nothing is counted otherwise.
func (c *MinuteCounter) Take(now time.Time, limit, items uint64) bool {
	c.Roll(now)
	if items > limit-c.n {
		return false
	}
	c.n += items
	return true
}
