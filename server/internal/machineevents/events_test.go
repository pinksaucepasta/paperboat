package machineevents

import (
	"context"
	"testing"
	"time"
)

// Waiting hosts are answered by notifications; the re-read backstop must stay a single query per held wait, or N idle
// daemons cost N/5 queries per second again.
func TestRecheckBackstopFiresAtMostOncePerWait(t *testing.T) {
	if MaxWait >= 2*recheckInterval {
		t.Fatalf("recheckInterval %v fires %d times in a MaxWait %v wait", recheckInterval, int(MaxWait/recheckInterval), MaxWait)
	}
}

func TestWatchWaitWakesByKeyTimesOutAndDrains(t *testing.T) {
	h := NewHub(nil, nil)
	ctx := context.Background()
	w := h.Watch("edge:a")
	defer w.Close()
	h.wake("edge:b") // another key does not wake it
	if woken, err := w.Wait(ctx, 30*time.Millisecond); woken || err != nil {
		t.Fatalf("wait after another key = %v, %v", woken, err)
	}
	h.wake("edge:a") // a wake before Wait is kept
	if woken, err := w.Wait(ctx, time.Second); !woken || err != nil {
		t.Fatalf("wait after its key = %v, %v", woken, err)
	}
	go h.wake("edge:a") // the wake is kept whether it lands before or while Wait holds
	started := time.Now()
	if woken, err := w.Wait(ctx, 5*time.Second); !woken || err != nil || time.Since(started) > time.Second {
		t.Fatalf("held wait = %v, %v after %v", woken, err, time.Since(started))
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Wait(canceled, time.Second); err == nil {
		t.Fatal("an abandoned wait returned no error")
	}
	h.Drain()
	if woken, err := w.Wait(ctx, 5*time.Second); woken || err != nil {
		t.Fatalf("wait while draining = %v, %v", woken, err)
	}
}

// An account may wait only on topics the hub also publishes, and bad input is refused before any query.
func TestWaitAccountRefusesWhatAnAccountMayNotWaitOn(t *testing.T) {
	for _, topic := range accountTopics {
		if !ValidTopic(topic) {
			t.Errorf("account topic %q is not a topic Publish accepts", topic)
		}
	}
	for _, topic := range []string{TopicConfig, TopicPeerNetwork, TopicRecipe, TopicRecordingPolicy, "billing"} {
		if ValidAccountTopic(topic) {
			t.Errorf("%q is waitable by an account", topic)
		}
	}
	h := NewHub(nil, nil)
	for name, call := range map[string]func() error{
		"no account":      func() error { _, err := h.WaitAccount(context.Background(), "", nil, time.Second); return err },
		"no wait":         func() error { _, err := h.WaitAccount(context.Background(), "a", nil, 0); return err },
		"too long a wait": func() error { _, err := h.WaitAccount(context.Background(), "a", nil, MaxWait+1); return err },
		"host-only topic": func() error {
			_, err := h.WaitAccount(context.Background(), "a", map[string]int64{TopicConfig: 0}, time.Second)
			return err
		},
		"negative": func() error {
			_, err := h.WaitAccount(context.Background(), "a", map[string]int64{TopicInventory: -1}, time.Second)
			return err
		},
	} {
		if err := call(); err != ErrInvalid {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}
