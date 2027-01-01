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
		case "192.0.2.1:1":
			time.Sleep(time.Duration(5+calls.Add(1)%3) * time.Millisecond)
			return nil
		case "192.0.2.2:1":
			time.Sleep(30 * time.Millisecond)
			return nil
		case "192.0.2.3:1":
			return errors.New("refused")
		default: // silent: only the attempt deadline ends it
			<-ctx.Done()
			return ctx.Err()
		}
	}
	targets := []Target{{"node_slow", "192.0.2.2:1"}, {"node_down", "192.0.2.3:1"}, {"node_fast", "192.0.2.1:1"}}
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
		targets = append(targets, Target{NodeID: string(rune('a'+i%26)) + string(rune('A'+i/26)), Address: "192.0.2.1:1"})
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

// rounds drives a Reporter the way the watcher does, one round a minute, and records when it reported what.
type rounds struct {
	Reporter
	at      time.Time
	minute  int
	refuse  func(minute int) bool
	sent    []int // the minutes of the reports taken
	tried   []int
	last    []Measurement
	lasting []string
}

func newRounds() *rounds {
	r := &rounds{at: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	r.Report = func(_ context.Context, m []Measurement) error {
		r.tried = append(r.tried, r.minute)
		if r.refuse != nil && r.refuse(r.minute) {
			return errors.New("unavailable")
		}
		r.sent, r.last = append(r.sent, r.minute), m
		return nil
	}
	r.OnFailure = func(stage string, _ error, lasting bool) {
		if lasting {
			r.lasting = append(r.lasting, stage)
		}
	}
	return r
}

func (r *rounds) run(minutes int, woke bool, m ...Measurement) {
	for range minutes {
		r.Observe(context.Background(), r.at.Add(time.Duration(r.minute)*time.Minute), woke, m)
		r.minute++
		woke = false
	}
}

var near = Measurement{NodeID: "a", RTTMillis: 20}

// The first round is reported at once, then about every Interval: never older than the server shows a value.
func TestReporterReportsAtOnceThenEveryInterval(t *testing.T) {
	r := newRounds()
	r.run(120, false, near)
	if len(r.sent) == 0 || r.sent[0] != 0 {
		t.Fatalf("reports at minutes %v, want the first at 0", r.sent)
	}
	for i := 1; i < len(r.sent); i++ {
		if gap := r.sent[i] - r.sent[i-1]; gap < 12 || gap > 19 {
			t.Fatalf("reports at minutes %v: a gap of %d, want about 15", r.sent, gap)
		}
	}
}

// A report refused at the start is sent again after about 1, 2, 4 minutes, and a long series of refusals never waits
// longer than the interval; the streak is told once.
func TestReporterRetriesSoonAndNeverWaitsAnHour(t *testing.T) {
	r := newRounds()
	r.refuse = func(minute int) bool { return minute < 90 }
	r.run(120, false, near)
	for i := 1; i < len(r.tried); i++ {
		if gap := r.tried[i] - r.tried[i-1]; gap > 19 || i == 1 && gap > 2 {
			t.Fatalf("tries at minutes %v: a gap of %d", r.tried, gap)
		}
	}
	if len(r.sent) == 0 || r.sent[0] > 90+19 {
		t.Fatalf("reports at minutes %v, want one soon after the server takes them again", r.sent)
	}
	if len(r.lasting) != 1 || r.lasting[0] != "report" {
		t.Fatalf("lasting failures told: %v, want one", r.lasting)
	}
}

// A network change is reported without waiting for the interval, also while an earlier report was being refused, and
// a relay that appears or moves clearly is reported within ChangeGap.
func TestReporterReportsChangesSooner(t *testing.T) {
	r := newRounds()
	r.run(7, false, near)
	r.run(1, true, near) // the network changed at minute 7
	if r.sent[len(r.sent)-1] != 7 {
		t.Fatalf("reports at minutes %v, want one at the network change", r.sent)
	}
	r.run(6, false, near, Measurement{NodeID: "b", RTTMillis: 90})
	if got := r.sent[len(r.sent)-1]; got != 12 {
		t.Fatalf("reports at minutes %v, want the new relay ChangeGap after the last", r.sent)
	}
	r.refuse = func(minute int) bool { return minute < 60 }
	r.run(30, false, near) // refused; the next try is up to 18 minutes off
	r.refuse = nil
	before := r.minute
	r.run(1, true, near)
	if r.sent[len(r.sent)-1] != before {
		t.Fatalf("reports at minutes %v, want one at the network change at %d", r.sent, before)
	}
}

// Relays that stop answering are reported as such after SilentRounds rounds, not on one bad round, and their return
// at once.
func TestReporterSaysWhenNoRelayAnswers(t *testing.T) {
	r := newRounds()
	r.run(2, false, near)
	r.run(1, false) // one bad round
	r.run(2, false, near)
	if len(r.sent) != 1 {
		t.Fatalf("one silent round was reported: %v", r.sent)
	}
	r.run(3, false)
	if got := r.sent[len(r.sent)-1]; got != 7 || len(r.last) != 0 {
		t.Fatalf("reports at minutes %v (last %v), want the silence at minute 7", r.sent, r.last)
	}
	r.run(1, false, near)
	if got := r.sent[len(r.sent)-1]; got != 8 || len(r.last) != 1 {
		t.Fatalf("reports at minutes %v (last %v), want the answer at minute 8", r.sent, r.last)
	}
}

// One connect per node and round; the report keeps the node's fastest of its last rounds, so a single
// slow handshake does not show, and a node that stops answering is dropped.
func TestSmoothingOverTheLastRounds(t *testing.T) {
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
		Targets: func(context.Context) ([]Target, error) {
			return []Target{{"eu", "192.0.2.1:1"}, {"us", "192.0.2.2:1"}}, nil
		},
		Dial: func(_ context.Context, address string) error {
			if address == "192.0.2.2:1" {
				return errors.New("timeout")
			}
			return nil
		},
		Observe: func(_ context.Context, _ time.Time, _ bool, p []string, m []Measurement) { probed, got = p, m },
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
	woken := make(chan bool, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &Watcher{
		Targets: func(context.Context) ([]Target, error) { return []Target{{"eu", "192.0.2.1:1"}}, nil },
		Dial:    func(context.Context, string) error { return nil },
		Observe: func(_ context.Context, _ time.Time, woke bool, _ []string, _ []Measurement) { woken <- woke },
		Wake:    func() <-chan struct{} { return wake },
		First:   time.Millisecond,
		Every:   time.Hour, // the periodic round never comes in this test
	}
	go w.Run(ctx)
	if <-woken {
		t.Fatal("the first round is no network change")
	}
	wake <- struct{}{}
	select {
	case woke := <-woken:
		if !woke {
			t.Fatal("the round after a link change did not say so")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no probe after a link change")
	}
}

// A service that starts before it can list its relays does not wait a whole interval for the home relay.
func TestWatcherRetriesSoonUntilARelayAnswered(t *testing.T) {
	observed := make(chan struct{}, 1)
	calls := 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &Watcher{
		Targets: func(context.Context) ([]Target, error) {
			if calls++; calls == 1 {
				return nil, errors.New("not ready")
			}
			return []Target{{"eu", "192.0.2.1:1"}}, nil
		},
		Dial:    func(context.Context, string) error { return nil },
		Observe: func(context.Context, time.Time, bool, []string, []Measurement) { observed <- struct{}{} },
		First:   time.Millisecond,
		Every:   time.Hour,
	}
	go w.Run(ctx)
	select {
	case <-observed:
	case <-time.After(5 * time.Second):
		t.Fatal("the failed first round was not retried")
	}
}
