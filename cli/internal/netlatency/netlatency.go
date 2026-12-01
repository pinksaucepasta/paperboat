// Package netlatency measures how long this machine takes to reach the relays it can use and
// reports the times to the control plane for display. The numbers never choose a path.
package netlatency

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	// FirstReportDelay lets the daemon finish starting before the first probe.
	FirstReportDelay = 30 * time.Second
	// Interval is the usual time between reports; each wait varies by up to 20% so machines spread out.
	// The numbers are only displayed, so a fleet need not dial every relay every few minutes.
	Interval = 15 * time.Minute
	// ProbeTimeout bounds one connection attempt; a slower node is left out of the report.
	ProbeTimeout = 3 * time.Second
	// Attempts per node and round. One connect per round, and the report carries the fastest of the
	// node's last SmoothingRounds rounds: as steady as the best of three, at a third of the connects.
	Attempts = 1
	// SmoothingRounds is how many rounds a node's reported time is the minimum over.
	SmoothingRounds = 3
	// MaxTargets bounds one report, matching the server.
	MaxTargets = 64
	// MaxBackoff caps the wait after repeated failed rounds.
	MaxBackoff = time.Hour
	// MaxLatency is the server's upper bound for one measurement.
	MaxLatency = 10 * time.Second

	concurrentProbes = 8
)

// Target is one relay and the host:port to time a connection to.
type Target struct {
	NodeID  string
	Address string
}

// Measurement is the fastest successful connect time to a node, in milliseconds (at least 1).
type Measurement struct {
	NodeID    string `json:"node_id"`
	RTTMillis int64  `json:"rtt_ms"`
}

// Dial opens a connection to address; the default is a plain TCP connect.
type Dial func(ctx context.Context, address string) error

func tcpDial(ctx context.Context, address string) error {
	var dialer net.Dialer
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return connection.Close()
}

// Probe times Attempts connections to every target and returns the fastest success per node,
// fastest first. Nodes that never answered within ProbeTimeout are absent.
func Probe(ctx context.Context, targets []Target, dial Dial) []Measurement {
	if dial == nil {
		dial = tcpDial
	}
	if len(targets) > MaxTargets {
		targets = targets[:MaxTargets]
	}
	var (
		mu      sync.Mutex
		results = make([]Measurement, 0, len(targets))
		wg      sync.WaitGroup
		slots   = make(chan struct{}, concurrentProbes)
	)
	for _, target := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			// A dial that succeeds within the clock's resolution measures 0 (Windows ticks at about
			// 16 ms), so success is tracked apart from the duration.
			best, measured := time.Duration(0), false
			for range Attempts {
				attempt, cancel := context.WithTimeout(ctx, ProbeTimeout)
				started := time.Now()
				err := dial(attempt, target.Address)
				elapsed := time.Since(started)
				cancel()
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

// Reporter probes and reports on a schedule until its context ends. A failed round is passed to
// OnFailure and retried at the next interval; it never stops the daemon.
type Reporter struct {
	Targets   func(context.Context) ([]Target, error)
	Report    func(context.Context, []Measurement) error
	OnFailure func(stage string, err error)
	Dial      Dial
	First     time.Duration // zero means FirstReportDelay
	Every     time.Duration // zero means Interval

	recent map[string][]int64 // the last SmoothingRounds measurements of each node still answering
	// newTimer starts the wait before a round; nil is a real timer. Tests fire it at once.
	newTimer func(time.Duration) (<-chan time.Time, func() bool)
}

// smooth replaces each measurement with the fastest of the node's last SmoothingRounds rounds and
// forgets nodes that did not answer this round.
func (r *Reporter) smooth(measurements []Measurement) []Measurement {
	return smoothWindow(&r.recent, measurements)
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

// Run blocks until ctx ends.
func (r *Reporter) Run(ctx context.Context) {
	wait := r.First
	if wait == 0 {
		wait = FirstReportDelay
	}
	every := r.Every
	if every == 0 {
		every = Interval
	}
	newTimer := r.newTimer
	if newTimer == nil {
		newTimer = func(d time.Duration) (<-chan time.Time, func() bool) { t := time.NewTimer(d); return t.C, t.Stop }
	}
	failures := 0
	for {
		fired, stop := newTimer(jittered(wait))
		select {
		case <-ctx.Done():
			stop()
			return
		case <-fired:
		}
		if r.once(ctx) {
			failures = 0
		} else {
			failures = min(failures+1, 4)
		}
		wait = nextWait(every, failures)
	}
}

// nextWait is the wait before the next round after failures failed rounds in a row: a server that
// cannot take reports (not deployed yet, refusing) is asked less and less often.
func nextWait(every time.Duration, failures int) time.Duration {
	return min(every<<failures, MaxBackoff)
}

// once runs one round and reports whether it ended well (nothing to measure counts as well).
func (r *Reporter) once(ctx context.Context) bool {
	fail := func(stage string, err error) bool {
		if r.OnFailure != nil && ctx.Err() == nil {
			r.OnFailure(stage, err)
		}
		return false
	}
	targets, err := r.Targets(ctx)
	if err != nil {
		return fail("targets", err)
	}
	if len(targets) == 0 {
		return true
	}
	measurements := Probe(ctx, targets, r.Dial)
	if len(measurements) == 0 {
		return fail("probe", errors.New("no relay answered"))
	}
	if err := r.Report(ctx, r.smooth(measurements)); err != nil {
		return fail("report", err)
	}
	return true
}

// WatchInterval is the usual time between a Watcher's rounds, like Tailscale's periodic netcheck: frequent enough
// that this machine's home relay follows the network and an idle machine always has a fresh latency per relay.
const WatchInterval = time.Minute

// Watcher probes the relays on a schedule for this machine's own use (its home relay, pb relay list) and hands each
// round to Observe: every relay probed and the smoothed time of each that answered. Nothing is sent anywhere.
type Watcher struct {
	Targets func(context.Context) ([]Target, error)
	Observe func(at time.Time, probed []string, measurements []Measurement)
	Dial    Dial
	First   time.Duration // zero means 5 s
	Every   time.Duration // zero means WatchInterval
	// Wake, when set, returns a channel that fires on a network or link change; the watcher then probes at once, as
	// Tailscale re-runs netcheck on a link change (wgengine/userspace.go linkChange → magicsock ReSTUN). It is asked
	// again before each wait (the runtime behind it can be replaced).
	Wake func() <-chan struct{}

	mu     sync.Mutex
	recent map[string][]int64
}

// Run blocks until ctx ends. A failed round is retried at the next interval.
func (w *Watcher) Run(ctx context.Context) {
	wait := cmpOr(w.First, 5*time.Second)
	for {
		var wake <-chan struct{}
		if w.Wake != nil {
			wake = w.Wake()
		}
		timer := time.NewTimer(jittered(wait))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-wake:
			timer.Stop()
		}
		w.Once(ctx)
		wait = cmpOr(w.Every, WatchInterval)
	}
}

// Once runs one round now (also on demand, when a fresh number is asked for) and reports whether any relay answered.
func (w *Watcher) Once(ctx context.Context) bool {
	targets, err := w.Targets(ctx)
	if err != nil || len(targets) == 0 {
		return false
	}
	if len(targets) > MaxTargets {
		targets = targets[:MaxTargets]
	}
	measurements := Probe(ctx, targets, w.Dial)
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
		w.Observe(time.Now(), probed, smoothed)
	}
	return len(smoothed) > 0
}

func cmpOr(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
