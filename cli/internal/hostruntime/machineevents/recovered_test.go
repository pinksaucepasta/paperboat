package machineevents_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

// A stream that comes back after a long time wakes every consumer once, whatever topics moved: the peer-network renewal then idles on a 15-25 minute fallback, not a short poll.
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
// again now; everything else is refreshed once in the next five minutes, not by the whole fleet in the same second.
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
					default:
						t.Fatal("the later refresh never came")
					}
				}
			})
		})
	}
}
