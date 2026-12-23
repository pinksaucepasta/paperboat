package machineevents

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A resting machine's wait finds the same generations as the last one: it reads nothing, and a change still ends it.
func TestWaitWithNothingNewReadsNothingOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	machine := f.mine + "_m"
	waitListening(t, f.ctx, f.database)
	known, err := f.hub.Wait(f.ctx, machine, map[string]int64{TopicPreviews: 0, TopicInventory: 0}, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{TopicPreviews, TopicInventory} {
		if _, ok := known[topic]; !ok {
			known[topic] = 0
		}
	}
	// Whatever the fixture's own writes still notify has been read once this holds.
	statements := func() int64 {
		var n atomic.Int64
		f.database.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
			n.Add(1)
			return ctx, func(string) {}
		})
		defer f.database.SetQueryObserver(nil)
		if changed, err := f.hub.Wait(f.ctx, machine, known, 100*time.Millisecond); err != nil || len(changed) != 0 {
			t.Fatalf("resting wait = %v, %v", changed, err)
		}
		return n.Load()
	}
	for deadline := time.Now().Add(10 * time.Second); statements() != 0; {
		if time.Now().After(deadline) {
			t.Fatal("a wait that finds nothing new still reads the database")
		}
	}
	for _, publish := range []struct {
		topic string
		run   func() error
	}{
		{TopicPreviews, func() error {
			return Publish(f.ctx, f.database.Pool(), []string{machine}, TopicPreviews)
		}},
		{TopicInventory, func() error { return PublishAccount(f.ctx, f.database.Pool(), f.mine, TopicInventory) }},
	} {
		answer := make(chan map[string]int64, 1)
		go func() {
			changed, err := f.hub.Wait(f.ctx, machine, known, MaxWait)
			if err != nil {
				t.Error(err)
			}
			answer <- changed
		}()
		waitSubscribed(t, f.hub, machine, accountKey(f.mine))
		if err := publish.run(); err != nil {
			t.Fatal(err)
		}
		select {
		case changed := <-answer:
			if changed[publish.topic] <= known[publish.topic] {
				t.Fatalf("%s answered %v, known %v", publish.topic, changed, known)
			}
			known[publish.topic] = changed[publish.topic]
		case <-time.After(10 * time.Second):
			t.Fatalf("a change of %s did not end the wait", publish.topic)
		}
	}
}
