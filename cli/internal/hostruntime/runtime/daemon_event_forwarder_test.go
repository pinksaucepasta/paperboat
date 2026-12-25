//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestWorkerForwardsDaemonTopicsFromSingleWait(t *testing.T) {
	hub, _, plane := eventstest.Start(t, time.Hour, machineevents.DaemonTopics...)
	var refuse atomic.Bool
	refused := make(chan struct{}, 1)
	pushed := make(chan localapi.MachineEventPush, 16)
	forwarder := newDaemonEventForwarder(hub, "machine_test", func(_ context.Context, push localapi.MachineEventPush) error {
		if refuse.Load() {
			select {
			case refused <- struct{}{}:
			default:
			}
			return errors.New("daemon restarting")
		}
		pushed <- push
		return nil
	})
	if err := forwarder.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer forwarder.Shutdown(context.Background())
	next := func() localapi.MachineEventPush { // the next one that names topics: heartbeats and health have none
		t.Helper()
		for deadline := time.After(3 * time.Second); ; {
			select {
			case push := <-pushed:
				if len(push.Topics) > 0 {
					return push
				}
			case <-deadline:
				t.Fatal("daemon missed worker push")
			}
		}
	}
	for _, topic := range machineevents.DaemonTopics {
		plane.Publish(topic)
		push := next()
		if push.MachineID != "machine_test" || len(push.Topics) != 1 || push.Topics[0] != topic {
			t.Fatalf("push = %+v; want %s only", push, topic)
		}
	}
	// A failed local delivery must remain pending when another topic wakes the
	// forwarder; otherwise a daemon restart loses invalidations until safety polls.
	refuse.Store(true)
	plane.Publish(machineevents.TopicRecipe)
	select {
	case <-refused:
	case <-time.After(3 * time.Second):
		t.Fatal("local delivery failure was not exercised")
	}
	refuse.Store(false)
	plane.Publish(machineevents.TopicInventory)
	found := map[machineevents.Topic]bool{}
	for !found[machineevents.TopicRecipe] || !found[machineevents.TopicInventory] {
		for _, topic := range next().Topics {
			found[topic] = true
		}
	}
	// An unauthorized wait wakes caches even when no generation moved.
	plane.FailNextWith(1, 401)
	gotAll := false
	for !gotAll {
		push := next()
		gotAll = len(push.Topics) == len(machineevents.DaemonTopics)
	}
	// Every server request belongs to the same worker stream and includes the
	// union; the local forwarder creates no independent server request source.
	for _, request := range plane.Requests() {
		for _, topic := range machineevents.DaemonTopics {
			if _, ok := request[string(topic)]; !ok {
				t.Fatalf("worker wait missing %s", topic)
			}
		}
	}
}

// The daemon dials on the authority it holds only while it hears changes, so it learns at once that the worker's event
// stream broke, not at the next 30 s heartbeat.
func TestWorkerTellsTheDaemonAtOnceThatItsEventStreamBroke(t *testing.T) {
	hub, _, plane := eventstest.Start(t, time.Hour, machineevents.DaemonTopics...)
	pushed := make(chan localapi.MachineEventPush, 16)
	forwarder := newDaemonEventForwarder(hub, "machine_test", func(_ context.Context, push localapi.MachineEventPush) error {
		pushed <- push
		return nil
	})
	for deadline := time.Now().Add(3 * time.Second); !hub.Healthy(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the event stream did not start")
		}
	}
	if err := forwarder.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer forwarder.Shutdown(context.Background())
	if push := <-pushed; !push.Healthy {
		t.Fatalf("first push = %+v, want healthy", push)
	}
	plane.FailNext(1)                                              // the server process died with the wait it held: the proxy answers for it
	for deadline, told := time.After(time.Second), false; !told; { // the wait loop reconnects after 1-6 s
		select {
		case push := <-pushed:
			told = !push.Healthy
		case <-deadline:
			t.Fatal("the daemon was not told that the event stream broke")
		}
	}
	// Nor does it wait for the heartbeat to hear that it is back: a break it takes for longer than it was makes it read
	// everything again.
	for deadline := time.After(15 * time.Second); ; {
		select {
		case push := <-pushed:
			if !push.Healthy {
				continue
			}
			return
		case <-deadline:
			t.Fatal("the daemon was not told that the event stream is back")
		}
	}
}

func TestDaemonPushUIDIsNeverNegative(t *testing.T) {
	if daemonPushUID() < 0 {
		t.Fatal("daemon push uid must be valid on every OS (Windows os.Geteuid is -1)")
	}
}
