// Package netlatency measures how long this machine takes to reach the nodes it can use, relays and tunnel edges alike: a node is
// measured once whatever it serves, and the home relay and the regions of the workspace are chosen from the same time.
package netlatency

import (
	"context"
	"math/rand/v2"
	"net"
	"slices"
	"sort"
	"sync"
	"syscall"
	"time"
)

const (
	// ProbeTimeout bounds one connection attempt; a slower node is left out of the round.
	ProbeTimeout = 3 * time.Second
	// MeasureTimeout bounds the nodes a tunnel round waits for: a new machine waits no longer than that before it connects.
	MeasureTimeout = time.Second
	// Attempts per node and round. One connect per round, and the result carries the fastest of the
	// node's last SmoothingRounds rounds: as steady as the best of three, at a third of the connects.
	Attempts = 1
	// SmoothingRounds is how many rounds a node's time is the minimum over.
	SmoothingRounds = 3
	// MaxTargets bounds one round.
	MaxTargets = 64
	// MaxLatency is the server's upper bound for one measurement.
	MaxLatency = 10 * time.Second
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

// Dial opens a connection to address; the default is a plain TCP connect.
type Dial func(ctx context.Context, address string) error

// connect opens and closes a TCP connection and returns when its setup began: after the name was looked up, which takes as long as the
// resolver does and says nothing about the node.
func connect(ctx context.Context, address string) (start time.Time, err error) {
	var once sync.Once
	dialer := &net.Dialer{Control: func(string, string, syscall.RawConn) error {
		once.Do(func() { start = time.Now() })
		return nil
	}}
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return time.Time{}, err
	}
	_ = connection.Close()
	return start, nil
}

// Measure is one Probe within MeasureTimeout.
func Measure(ctx context.Context, targets []Target, dial Dial) []Measurement {
	ctx, cancel := context.WithTimeout(ctx, MeasureTimeout)
	defer cancel()
	return Probe(ctx, targets, dial)
}

// Probe times Attempts connections to every target, all at the same time, and returns the fastest success per node,
// fastest first. Nodes that never answered within ProbeTimeout are absent.
func Probe(ctx context.Context, targets []Target, dial Dial) []Measurement {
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
				attempt, cancel := context.WithTimeout(ctx, ProbeTimeout)
				started := time.Now()
				var err error
				if dial != nil {
					err = dial(attempt, target.Address)
				} else {
					started, err = connect(attempt, target.Address)
				}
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

// smoothWindow replaces each measurement with the fastest of the node's last SmoothingRounds rounds and forgets nodes that
// did not answer this round.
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
