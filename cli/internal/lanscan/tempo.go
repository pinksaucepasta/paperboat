package lanscan

import "time"

// How a full check of one device paces itself. The method is that of the fast connect scanners (RustScan, masscan) and
// of TCP: wait as long as this device's answers need (RFC 6298), hold back when answers queue up, and believe a silence
// only after asking again.
const (
	sweepCeiling    = time.Second            // no port is waited for longer: a LAN answers in milliseconds
	sweepFloor      = 100 * time.Millisecond // nor shorter on the first try
	sweepRetryFloor = 300 * time.Millisecond // nor on a later one: a sleeping radio takes its time
	sweepQueue      = 25 * time.Millisecond  // an answer this much slower than usual-fastest waited in a queue
	sweepStart      = 128                    // connects at once at first: it doubles while the device keeps up
	sweepFewest     = 16
	sweepRound      = 256  // ports between two decisions
	sweepLate       = 20   // late answers that are enough to decide before the round ends
	sweepHurried    = 2000 // starts a second once a device dropped connects; a quarter of it from then on
	sweepSlowest    = 100
	sweepTries      = 4
)

// Tempo decides how many connects of a check wait at once, how long each may take and when to hold back. It has no
// clock and no socket. SweepPorts keeps it up to date, and the next part of the same check goes on with it.
type Tempo struct {
	Max       int `json:"max"`                  // connects at once it may ever use
	PerSecond int `json:"per_second,omitempty"` // starts a second at most; 0: no limit
	InFlight  int `json:"in_flight,omitempty"`  // connects at once now

	Mean    time.Duration `json:"mean,omitempty"` // of the answer times, smoothed; 0 until the device answered
	Spread  time.Duration `json:"spread,omitempty"`
	Fastest time.Duration `json:"fastest,omitempty"`
	Refused int           `json:"refused,omitempty"` // a port it refused, to ask again whether it still answers
	Held    bool          `json:"held,omitempty"`    // the last round held back for late answers
	Patient bool          `json:"patient,omitempty"` // holding back did not help: the device is just slow

	round, answers, late, quiet int
}

// timeout is how long one port may take to answer.
func (t *Tempo) timeout(retry bool) time.Duration {
	if t.Mean == 0 {
		return sweepCeiling
	}
	d := t.Mean + max(4*t.Spread, t.Mean/2)
	if retry {
		return min(max(2*d, sweepRetryFloor), sweepCeiling)
	}
	return min(max(d, sweepFloor), sweepCeiling)
}

// answered takes in a port that was open or refused after took.
func (t *Tempo) answered(took time.Duration) {
	took = max(took, time.Microsecond)
	t.round, t.answers = t.round+1, t.answers+1
	if t.Mean == 0 {
		t.Mean, t.Spread, t.Fastest = took, took/2, took
	} else {
		t.Spread = (3*t.Spread + (t.Mean - took).Abs()) / 4
		t.Mean = (7*t.Mean + took) / 8
		t.Fastest = min(t.Fastest, took)
	}
	if took > t.Fastest*3/2+sweepQueue {
		t.late++
	}
}

// silent takes in a port nothing came back from.
func (t *Tempo) silent() { t.round, t.quiet = t.round+1, t.quiet+1 }

// due: a round is over, or so many answers are late that more of the same would only make it worse.
func (t *Tempo) due() bool {
	return t.round >= sweepRound || !t.Patient && t.late >= sweepLate && t.late*10 >= t.answers
}

// doubts: much of the round was silent although the device refuses ports, so it may be dropping connects. Asking the
// refused port again tells that from a firewall that drops some ports.
func (t *Tempo) doubts() bool { return t.Refused != 0 && t.quiet*10 > t.round }

// decide sets the next round's pace. dropping: the device stopped answering a port it had refused.
func (t *Tempo) decide(dropping bool) {
	late := !t.Patient && t.answers >= sweepLate && t.late*10 >= t.answers
	switch {
	case dropping:
		if t.PerSecond == 0 || t.PerSecond > sweepHurried {
			t.PerSecond = sweepHurried
		} else {
			t.PerSecond = max(t.PerSecond/4, min(sweepSlowest, t.PerSecond))
		}
		t.InFlight = max(t.InFlight/8, min(sweepFewest, t.Max))
	case late && t.Held: // some devices only answer so fast: no reason to crawl
		t.Patient, t.InFlight = true, t.Max
	case late:
		t.InFlight = max(t.InFlight/8, min(sweepFewest, t.Max))
	case t.answers < sweepLate || t.late*20 <= t.answers:
		t.InFlight = min(t.InFlight*2, t.Max)
	}
	t.Held = late && !dropping
	t.round, t.answers, t.late, t.quiet = 0, 0, 0, 0
}
