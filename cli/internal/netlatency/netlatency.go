// Package netlatency measures how long this machine takes to reach the nodes it can use, relays and tunnel edges alike: a node is
// measured once whatever it serves, and the home relay and the regions of the workspace are chosen from the same time. The relays'
// times are reported to the control plane, which shows them.
package netlatency

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnscap"
)

const (
	// Interval is the usual time between reports; each wait varies by up to 20% so machines spread out.
	// The numbers are only displayed. The server shows a value for an hour.
	Interval = 15 * time.Minute
	// ChangeGap is the least time between two reports that a change brings forward.
	ChangeGap = 5 * time.Minute
	// ProbeTimeout bounds one connection attempt; a slower node is left out of the report.
	ProbeTimeout = 3 * time.Second
	// MeasureTimeout bounds each connection a tunnel round waits for: a new machine connects only after it.
	MeasureTimeout = time.Second
	// Attempts per node and round. One connect per round, and the report carries the fastest of the
	// node's last SmoothingRounds rounds: as steady as the best of three, at a third of the connects.
	Attempts = 1
	// SmoothingRounds is how many rounds a node's reported time is the minimum over.
	SmoothingRounds = 3
	// SilentRounds in a row without any relay answering are reported as such.
	SilentRounds = 3
	// EpisodeFailures in a row make a failing streak worth an error report.
	EpisodeFailures = 3
	// MaxTargets bounds one report, matching the server.
	MaxTargets = 64
	// MaxLatency is the server's upper bound for one measurement.
	MaxLatency = 10 * time.Second

	reportTimeout = 10 * time.Second
)

// Target is one node and the host:port to time a connection to.
type Target struct {
	NodeID  string `json:"node_id"`
	Address string `json:"address"`
}

// Measurement is the fastest successful connect time to a node, in milliseconds (at least 1).
type Measurement struct {
	NodeID    string `json:"node_id"`
	RTTMillis int64  `json:"rtt_ms"`
}

// Dial opens a connection to address; nil is the shared probe's TCP connect (dnscap.ConnectTime).
type Dial func(ctx context.Context, address string) error

// Probe times Attempts connections to every target, all at the same time, and returns the fastest success per node,
// fastest first. Nodes that never answered within ProbeTimeout are absent.
func Probe(ctx context.Context, targets []Target, dial Dial) []Measurement {
	return probe(ctx, targets, ProbeTimeout, dial)
}

// Measure is Probe within MeasureTimeout.
func Measure(ctx context.Context, targets []Target, dial Dial) []Measurement {
	return probe(ctx, targets, MeasureTimeout, dial)
}

func probe(ctx context.Context, targets []Target, timeout time.Duration, dial Dial) []Measurement {
	if len(targets) > MaxTargets {
		targets = targets[:MaxTargets]
	}
	var (
		mu      sync.Mutex
		results = make([]Measurement, 0, len(targets))
		wg      sync.WaitGroup
	)
	for _, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A dial that succeeds within the clock's resolution measures 0 (Windows ticks at about
			// 16 ms), so success is tracked apart from the duration.
			best, measured := time.Duration(0), false
			for range Attempts {
				elapsed, err := dnscap.ConnectTime(ctx, target.Address, timeout, dial)
				if err == nil && elapsed <= MaxLatency && (!measured || elapsed < best) {
					best, measured = elapsed, true
				}
				if ctx.Err() != nil {
					return
				}
			}
			if !measured {
				return
			}
			mu.Lock()
			results = append(results, Measurement{NodeID: target.NodeID, RTTMillis: max(1, best.Milliseconds())})
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(results, func(i, j int) bool {
		if results[i].RTTMillis != results[j].RTTMillis {
			return results[i].RTTMillis < results[j].RTTMillis
		}
		return results[i].NodeID < results[j].NodeID
	})
	return results
}

// Reporter sends a Watcher's rounds to the control plane for display: the first at once, then about every Interval,
// sooner (not within ChangeGap of the last) on a clear change or a network change, and a refused one again after 1, 2,
// 4… minutes, never longer than Interval. It is used by the watcher's goroutine only.
type Reporter struct {
	// Report sends the relays that answered; empty: none has for SilentRounds rounds.
	Report func(context.Context, []Measurement) error
	// OnFailure hears every failed round and report; lasting is true once per streak of EpisodeFailures.
	OnFailure func(stage string, err error, lasting bool)

	sent        map[string]int64 // the last report taken, per node
	sentAt, due time.Time        // wall clock: a computer that slept is due at once
	silent      int              // rounds in a row in which no relay answered
	refused     int              // reports in a row the server did not take
	streak      int
}

var errNoRelayAnswered = errors.New("no relay answered")

// Failed records a round that could not be run.
func (r *Reporter) Failed(stage string, err error) {
	r.streak++
	if r.OnFailure != nil {
		r.OnFailure(stage, err, r.streak == EpisodeFailures)
	}
}

// Observe takes one round; woke is true for the round a network or link change started.
func (r *Reporter) Observe(ctx context.Context, now time.Time, woke bool, measurements []Measurement) {
	now = now.Round(0)
	silent := len(measurements) == 0
	if silent {
		r.silent++
		r.Failed("probe", errNoRelayAnswered)
		if r.silent < SilentRounds {
			return
		}
	} else {
		r.silent = 0
		if r.refused == 0 {
			r.streak = 0
		}
	}
	if woke {
		r.refused, r.due = 0, r.sentAt.Add(ChangeGap)
	}
	if r.refused == 0 && !r.sentAt.IsZero() {
		switch {
		case silent != (len(r.sent) == 0): // relays stopped or started answering: say so now
			r.due = now
		case changed(r.sent, measurements) && r.sentAt.Add(ChangeGap).Before(r.due):
			r.due = r.sentAt.Add(ChangeGap)
		}
	}
	// A due time further off than any wait means the clock was set back.
	if now.Before(r.due) && r.due.Sub(now) <= 2*Interval {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	if err := r.Report(bounded, measurements); err != nil {
		if ctx.Err() == nil {
			r.refused++
			r.due = now.Add(jittered(min(time.Minute<<min(r.refused-1, 8), Interval)))
			r.Failed("report", err)
		}
		return
	}
	r.refused, r.sentAt, r.due = 0, now, now.Add(jittered(Interval))
	r.sent = make(map[string]int64, len(measurements))
	for _, m := range measurements {
		r.sent[m.NodeID] = m.RTTMillis
	}
}

// changed: a relay appeared or stopped answering, or a time moved by at least 20 ms and by half.
func changed(sent map[string]int64, measurements []Measurement) bool {
	if len(sent) != len(measurements) {
		return true
	}
	for _, m := range measurements {
		was, ok := sent[m.NodeID]
		moved := max(m.RTTMillis-was, was-m.RTTMillis)
		if !ok || moved >= 20 && 2*moved >= was {
			return true
		}
	}
	return false
}

func smoothWindow(recent *map[string][]int64, measurements []Measurement) []Measurement {
	next := make(map[string][]int64, len(measurements))
	out := make([]Measurement, 0, len(measurements))
	for _, m := range measurements {
		window := append((*recent)[m.NodeID], m.RTTMillis)
		if len(window) > SmoothingRounds {
			window = window[len(window)-SmoothingRounds:]
		}
		next[m.NodeID] = window
		out = append(out, Measurement{NodeID: m.NodeID, RTTMillis: slices.Min(window)})
	}
	*recent = next
	sort.Slice(out, func(i, j int) bool {
		if out[i].RTTMillis != out[j].RTTMillis {
			return out[i].RTTMillis < out[j].RTTMillis
		}
		return out[i].NodeID < out[j].NodeID
	})
	return out
}

func jittered(d time.Duration) time.Duration {
	return d - d/5 + time.Duration(rand.Int64N(int64(d)*2/5+1))
}

// WatchInterval is the usual time between a Watcher's rounds: frequent enough that this machine's home relay follows
// the network and an idle machine always has a fresh latency per relay.
const WatchInterval = time.Minute

// Watcher probes the relays on a schedule (this machine's home relay, pb relay list, the console's Network section) and
// hands each round to Observe: every relay probed and the smoothed time of each that answered.
type Watcher struct {
	Targets func(context.Context) ([]Target, error)
	Observe func(ctx context.Context, at time.Time, woke bool, probed []string, measurements []Measurement)
	Dial    Dial
	// Measure, when set, times the targets instead of Probe with Dial: a caller that has another's round.
	Measure func(context.Context, []Target) []Measurement
	First   time.Duration // zero means 1 s
	Every   time.Duration // zero means WatchInterval
	// Wake, when set, returns a channel that fires on a network or link change; the watcher then probes at once. It is
	// asked again before each wait (the runtime behind it can be replaced).
	Wake func() <-chan struct{}

	mu     sync.Mutex
	recent map[string][]int64
}

// Run blocks until ctx ends. Until a relay has answered, a failed round is retried sooner, doubling up to the interval.
func (w *Watcher) Run(ctx context.Context) {
	wait, answered := cmpOr(w.First, time.Second), false
	for {
		var wake <-chan struct{}
		if w.Wake != nil {
			wake = w.Wake()
		}
		timer := time.NewTimer(jittered(wait))
		woke := false
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-wake:
			timer.Stop()
			woke = true
		}
		answered = w.round(ctx, woke) || answered
		if answered {
			wait = cmpOr(w.Every, WatchInterval)
		} else {
			wait = min(2*wait, cmpOr(w.Every, WatchInterval))
		}
	}
}

// Once runs one round now (also on demand, when a fresh number is asked for) and reports whether any relay answered.
func (w *Watcher) Once(ctx context.Context) bool { return w.round(ctx, false) }

func (w *Watcher) round(ctx context.Context, woke bool) bool {
	targets, err := w.Targets(ctx)
	if err != nil || len(targets) == 0 {
		return false
	}
	if len(targets) > MaxTargets {
		targets = targets[:MaxTargets]
	}
	measure := w.Measure
	if measure == nil {
		measure = func(ctx context.Context, targets []Target) []Measurement { return Probe(ctx, targets, w.Dial) }
	}
	measurements := measure(ctx, targets)
	if ctx.Err() != nil {
		return false
	}
	probed := make([]string, len(targets))
	for i, target := range targets {
		probed[i] = target.NodeID
	}
	w.mu.Lock()
	smoothed := smoothWindow(&w.recent, measurements)
	w.mu.Unlock()
	if w.Observe != nil {
		w.Observe(ctx, time.Now(), woke, probed, smoothed)
	}
	return len(smoothed) > 0
}

func cmpOr(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
