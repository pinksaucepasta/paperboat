//go:build darwin || linux || windows

package runtime

import (
	"context"
	"os"
	goruntime "runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

type daemonEventForwarder struct {
	hub     *machineevents.Hub
	events  *machineevents.Subscription
	machine string
	push    func(context.Context, localapi.MachineEventPush) error
	cancel  context.CancelFunc
	done    chan struct{}
}

func newDaemonEventForwarder(hub *machineevents.Hub, machine string, push func(context.Context, localapi.MachineEventPush) error) *daemonEventForwarder {
	return &daemonEventForwarder{hub: hub, events: hub.Subscribe(machineevents.DaemonTopics...), machine: machine, push: push}
}

// daemonPushUID: Windows has no euid (os.Geteuid is -1); the worker runs as the enrolled owner, so
// CurrentPaths resolves that owner's pipe from the process token.
func daemonPushUID() int {
	if goruntime.GOOS == "windows" {
		return 0
	}
	return os.Geteuid()
}

func daemonClient() (*localapi.Client, error) {
	paths, err := localapi.CurrentPaths(daemonPushUID())
	if err != nil {
		return nil, err
	}
	return localapi.NewClient(paths.SocketPath, 2*time.Second)
}

func pushDaemonEvents(ctx context.Context, push localapi.MachineEventPush) error {
	client, err := daemonClient()
	if err != nil {
		return err
	}
	return client.PushMachineEvents(ctx, push)
}

func measureByDaemon(ctx context.Context, nodes []netlatency.Target) ([]netlatency.Measurement, error) {
	client, err := daemonClient()
	if err != nil {
		return nil, err
	}
	return client.Measure(ctx, nodes)
}

func (f *daemonEventForwarder) Start(ctx context.Context) error {
	ctx, f.cancel = context.WithCancel(ctx)
	f.done = make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(f.done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		sent := make(map[machineevents.Topic]int64)
		var invalidations uint64
		for {
			known, currentInvalidations := f.hub.Generations()
			push := localapi.MachineEventPush{MachineID: f.machine, Healthy: f.hub.Healthy()}
			for _, topic := range machineevents.DaemonTopics {
				if known[topic] > sent[topic] {
					push.Topics = append(push.Topics, topic)
				}
			}
			// Recovery and authorization failures wake all worker subscriptions
			// without moving a cursor. Preserve those invalidations too.
			if currentInvalidations != invalidations {
				push.Topics = append([]machineevents.Topic(nil), machineevents.DaemonTopics...)
			}
			// On a failed push retain the invalidations for the next heartbeat.
			if f.push(ctx, push) == nil {
				sent, invalidations = known, currentInvalidations
			}
			select {
			case <-ctx.Done():
				return
			case <-f.events.Changed():
			case <-f.hub.Turned(): // the daemon stops or starts trusting its authority to be current now, not at the next heartbeat
			case <-ticker.C:
			}
		}
	}()
	return nil
}

func (f *daemonEventForwarder) Shutdown(ctx context.Context) error {
	if f.cancel == nil {
		return nil
	}
	f.cancel()
	select {
	case <-f.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
