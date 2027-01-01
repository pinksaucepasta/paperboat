package machineevents_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
)

// The wait loop reaching the control plane again after failing signals Recovered, so a consumer with its own long retry
// (the offline audit uploader) goes at once instead of sitting out its backoff. A loop that never failed does not signal.
func TestRecoveredSignalsWhenTheWaitLoopSucceedsAgainAfterFailing(t *testing.T) {
	var calls atomic.Int32
	wait := func(ctx context.Context, _ map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
		switch calls.Add(1) {
		case 1: // healthy first
			return map[machineevents.Topic]int64{machineevents.TopicMachineAccess: 1}, nil
		case 2: // the control plane becomes unreachable
			return nil, errors.New("dial: no route")
		default: // and comes back; then the long poll holds
			if calls.Load() == 3 {
				return map[machineevents.Topic]int64{machineevents.TopicMachineAccess: 2}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	hub, err := machineevents.NewWithWaiter(wait, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hub.Subscribe(machineevents.TopicMachineAccess)
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hub.Shutdown(ctx)
	})
	select {
	case <-hub.Recovered():
	case <-time.After(10 * time.Second): // the loop's first backoff is about a second
		t.Fatalf("no recovery signal after %d waits", calls.Load())
	}
	select {
	case <-hub.Recovered():
		t.Fatal("a second signal without another failure")
	case <-time.After(200 * time.Millisecond):
	}
}

// A stream that comes back after a long time wakes every consumer once, whatever topics moved.
func TestRecoveryWakesEveryConsumer(t *testing.T) {
	var calls atomic.Int32
	wait := func(ctx context.Context, _ map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
		switch calls.Add(1) {
		case 1:
			return nil, errors.New("dial: no route")
		case 2: // back, and nothing moved
			return map[machineevents.Topic]int64{}, nil
		default:
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	hub, err := machineevents.NewWithWaiter(wait, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sub := hub.Subscribe(machineevents.TopicPeerNetwork)
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hub.Shutdown(ctx)
	})
	select {
	case <-sub.Changed():
	case <-time.After(10 * time.Second): // the loop's first backoff is about a second
		t.Fatalf("the stream came back after %d waits and the consumer was not woken", calls.Load())
	}
}

// The server holds a wait that names the current generations for up to 55 s; the first wait after a failure must not be
// held, or a machine whose network is back stays offline on the server meanwhile.
func TestTheFirstWaitAfterAFailureIsNotHeld(t *testing.T) {
	var calls, held atomic.Int32
	wait := func(ctx context.Context, known map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
		if calls.Add(1) == 2 {
			return nil, errors.New("dial: no route")
		}
		if known[machineevents.TopicConfig] < 7 {
			return map[machineevents.Topic]int64{machineevents.TopicConfig: 7}, nil
		}
		held.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	hub, err := machineevents.NewWithWaiter(wait, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hub.Subscribe(machineevents.TopicConfig)
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hub.Shutdown(ctx)
	})
	select {
	case <-hub.Recovered():
	case <-time.After(10 * time.Second): // the loop's first retry is spread over 1-6 s
		t.Fatalf("the wait that got through was held (%d held after %d waits)", held.Load(), calls.Load())
	}
}

// A server restart ends every machine's wait at once. The next answer says what moved meanwhile, so only that is read
// again; the whole fleet refreshing everything was the largest load a server ever saw.
// After an outage, or a sleep, everybody refreshes at once.
func TestAShortBreakWakesOnlyWhatMoved(t *testing.T) {
	for _, test := range []struct {
		name  string
		down  time.Duration
		short bool
	}{{"restart", 3 * time.Second, true}, {"outage", 3 * time.Minute, false}} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				var back atomic.Bool
				down := make(chan struct{})
				generation := map[machineevents.Topic]int64{machineevents.TopicMachineAccess: 3, machineevents.TopicTunnels: 5}
				wait := func(ctx context.Context, known map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
					if calls.Add(1) == 1 {
						return generation, nil
					}
					if !back.Load() {
						select {
						case <-down:
							return nil, errors.New("connection refused")
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					if known[machineevents.TopicMachineAccess] < 4 {
						return map[machineevents.Topic]int64{machineevents.TopicMachineAccess: 4, machineevents.TopicTunnels: 5}, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				hub, err := machineevents.NewWithWaiter(wait, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				moved, still := hub.Subscribe(machineevents.TopicMachineAccess), hub.Subscribe(machineevents.TopicTunnels)
				if err := hub.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				defer hub.Shutdown(context.Background())
				synctest.Wait()
				<-moved.Changed()
				<-still.Changed()
				close(down)
				time.Sleep(test.down)
				back.Store(true)
				<-hub.Recovered()
				synctest.Wait()
				select {
				case <-moved.Changed():
				default:
					t.Fatal("a change made during the break was not heard")
				}
				select {
				case <-still.Changed():
					if test.short {
						t.Fatal("a short break refreshed what had not changed")
					}
				default:
					if !test.short {
						t.Fatal("a long outage did not refresh everything")
					}
				}
				if test.short {
					time.Sleep(5 * time.Minute)
					synctest.Wait()
					select {
					case <-still.Changed():
						t.Fatal("a short break refreshed later what had not changed")
					default:
					}
				}
			})
		})
	}
}

// A machine whose connection broke hears nothing until a wait gets through again: after a break of a minute that has to
// be seconds after the server is back, or somebody who was just removed keeps their open terminal for as long. A server
// that stays away, or refuses, is asked less and less often.
func TestARevocationIsHeardSecondsAfterABreak(t *testing.T) {
	for _, down := range []time.Duration{5 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, 100 * time.Second} {
		for range 20 {
			synctest.Test(t, func(t *testing.T) {
				hub, calls, back := brokenHub(t, errors.New("connection reset"))
				defer hub.Shutdown(context.Background())
				revoked := hub.Subscribe(machineevents.TopicMachineAccess)
				time.Sleep(down)
				back.Store(true)
				at := time.Now()
				<-revoked.Changed()
				if late := time.Since(at); late > 7*time.Second {
					t.Fatalf("heard %s after the server was back from a break of %s (%d waits)", late, down, calls.Load())
				}
			})
		}
	}
	for name, refusal := range map[string]error{"away": errors.New("connection refused"), "refused": errorreport.HTTPStatusFailure(&http.Response{StatusCode: http.StatusForbidden})} {
		synctest.Test(t, func(t *testing.T) {
			hub, calls, _ := brokenHub(t, refusal)
			defer hub.Shutdown(context.Background())
			if name == "away" {
				time.Sleep(3 * time.Minute)
			} else {
				time.Sleep(time.Minute)
			}
			before := calls.Load()
			time.Sleep(10 * time.Minute)
			if made := calls.Load() - before; made > 21 {
				t.Fatalf("%s: %d waits in ten minutes", name, made)
			}
		})
	}
}

// The server's return after a break of a minute brings every machine back within seconds. Each hears what moved at once, and
// refreshes the rest within the next half minute, not all together; one that stopped meanwhile refreshes nothing.
func TestWhatDidNotMoveIsRefreshedSpreadOutAfterABreak(t *testing.T) {
	first, last := time.Hour, time.Duration(0)
	for n := range 60 {
		synctest.Test(t, func(t *testing.T) {
			hub, _, back := brokenHub(t, errors.New("connection reset"))
			defer hub.Shutdown(context.Background())
			moved, still := hub.Subscribe(machineevents.TopicMachineAccess), hub.Subscribe(machineevents.TopicTunnels)
			time.Sleep(time.Minute)
			back.Store(true)
			at := time.Now()
			<-moved.Changed()
			heard := time.Since(at)
			if heard > 7*time.Second {
				t.Fatalf("what moved was heard after %s", heard)
			}
			if n%6 == 0 {
				if err := hub.Shutdown(context.Background()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				select {
				case <-still.Changed():
					t.Fatal("refreshed after the hub was shut down")
				default:
				}
				return
			}
			<-still.Changed()
			after := time.Since(at)
			if after > 37*time.Second {
				t.Fatalf("the rest was refreshed after %s", after)
			}
			first, last = min(first, after-heard), max(last, after-heard)
			time.Sleep(time.Hour)
			synctest.Wait()
			select {
			case <-still.Changed():
				t.Fatal("refreshed twice")
			default:
			}
		})
	}
	if last-first < 15*time.Second {
		t.Fatalf("50 machines refreshed within %s of each other", last-first)
	}
}

// brokenHub is a started hub whose waits fail until back is set; then the first answers that something was revoked.
func brokenHub(t *testing.T, failure error) (hub *machineevents.Hub, calls *atomic.Int32, back *atomic.Bool) {
	calls, back = new(atomic.Int32), new(atomic.Bool)
	hub, err := machineevents.NewWithWaiter(func(ctx context.Context, known map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
		calls.Add(1)
		if !back.Load() {
			return nil, failure
		}
		if known[machineevents.TopicMachineAccess] < 4 {
			return map[machineevents.Topic]int64{machineevents.TopicMachineAccess: 4}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	hub.Subscribe(machineevents.TopicMachineAccess)
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return hub, calls, back
}
