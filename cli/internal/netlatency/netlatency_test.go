package netlatency

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeReportsTheFastestSuccessPerNodeAndSkipsSilentOnes(t *testing.T) {
	var calls atomic.Int32
	dial := func(ctx context.Context, address string) error {
		switch address {
		case "fast:1":
			time.Sleep(time.Duration(5+calls.Add(1)%3) * time.Millisecond)
			return nil
		case "slow:1":
			time.Sleep(30 * time.Millisecond)
			return nil
		case "down:1":
			return errors.New("refused")
		default: // silent: only the attempt deadline ends it
			<-ctx.Done()
			return ctx.Err()
		}
	}
	targets := []Target{{"node_slow", "slow:1"}, {"node_down", "down:1"}, {"node_fast", "fast:1"}}
	started := time.Now()
	got := Probe(t.Context(), targets, dial)
	if len(got) != 2 || got[0].NodeID != "node_fast" || got[1].NodeID != "node_slow" || got[0].RTTMillis < 1 || got[1].RTTMillis < 30 {
		t.Fatalf("measurements=%+v", got)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("probe was not concurrent: %v", time.Since(started))
	}
}

func TestProbeBoundsTargetsAndStopsWhenCanceled(t *testing.T) {
	var targets []Target
	for i := range MaxTargets + 20 {
		targets = append(targets, Target{NodeID: string(rune('a'+i%26)) + string(rune('A'+i/26)), Address: "x:1"})
	}
	var seen atomic.Int32
	got := Probe(t.Context(), targets, func(context.Context, string) error { seen.Add(1); return nil })
	if len(got) != MaxTargets || int(seen.Load()) != MaxTargets*Attempts {
		t.Fatalf("measured %d nodes with %d dials", len(got), seen.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := Probe(ctx, targets[:3], func(context.Context, string) error { return nil }); len(got) != 0 {
		t.Fatalf("canceled probe still reported %v", got)
	}
}

// One connect per node and round; the round keeps the node's fastest of its last rounds, so a single
// slow handshake does not show, and a node that stops answering is dropped.
func TestTimesAreSmoothedOverTheLastRounds(t *testing.T) {
	var recent map[string][]int64
	round := func(ms map[string]int64) map[string]int64 {
		var in []Measurement
		for node, rtt := range ms {
			in = append(in, Measurement{NodeID: node, RTTMillis: rtt})
		}
		out := map[string]int64{}
		for _, m := range smoothWindow(&recent, in) {
			out[m.NodeID] = m.RTTMillis
		}
		return out
	}
	round(map[string]int64{"a": 20, "b": 40})
	if got := round(map[string]int64{"a": 90, "b": 35}); got["a"] != 20 || got["b"] != 35 {
		t.Fatalf("second round = %v, want a=20 (fastest so far) b=35", got)
	}
	round(map[string]int64{"a": 80})
	if got := round(map[string]int64{"a": 70, "b": 50}); got["a"] != 70 || got["b"] != 50 {
		t.Fatalf("after three newer rounds = %v, want a=70 (20 left the window) and b restarted at 50", got)
	}
}

// The watcher hands every round to Observe with every relay probed, so a relay that did not answer is named as
// failed, and on demand (Once) it measures at once.
func TestWatcherObservesEveryProbedRelay(t *testing.T) {
	var probed []string
	var got []Measurement
	w := &Watcher{
		Targets: func(context.Context) ([]Target, error) { return []Target{{"eu", "eu:1"}, {"us", "us:1"}}, nil },
		Dial: func(_ context.Context, address string) error {
			if address == "us:1" {
				return errors.New("timeout")
			}
			return nil
		},
		Observe: func(_ time.Time, p []string, m []Measurement) { probed, got = p, m },
	}
	if !w.Once(t.Context()) {
		t.Fatal("a relay answered, yet the round failed")
	}
	if len(probed) != 2 || len(got) != 1 || got[0].NodeID != "eu" {
		t.Fatalf("probed %v measured %+v", probed, got)
	}
}

// A link change (Wi-Fi switch, roaming, wake from sleep) re-probes at once, not at the next periodic round.
func TestWatcherReprobesAtOnceOnLinkChange(t *testing.T) {
	wake := make(chan struct{}, 1)
	rounds := make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &Watcher{
		Targets: func(context.Context) ([]Target, error) { return []Target{{"eu", "eu:1"}}, nil },
		Dial:    func(context.Context, string) error { return nil },
		Observe: func(time.Time, []string, []Measurement) { rounds <- struct{}{} },
		Wake:    func() <-chan struct{} { return wake },
		First:   time.Millisecond,
		Every:   time.Hour, // the periodic round never comes in this test
	}
	go w.Run(ctx)
	<-rounds
	wake <- struct{}{}
	select {
	case <-rounds:
	case <-time.After(5 * time.Second):
		t.Fatal("no probe after a link change")
	}
}
