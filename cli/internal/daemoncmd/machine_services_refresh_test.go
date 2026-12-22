package daemoncmd

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

type countingServiceApplier struct{ applied atomic.Int32 }

func (a *countingServiceApplier) ApplyServices(context.Context, []api.MachineServicesMachine) error {
	a.applied.Add(1)
	return nil
}

// woken is a machine_services topic that has already moved.
func woken() chan struct{} {
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	return changed
}

// A daemon fetches the service list only on the machine_services topic or a nudge: not at start, where the first
// inventory reads it, and not before every short server lease ends (one GET every ~7 s per idle machine).
func TestMachineServicesAreFetchedOnlyOnTopicOrNudge(t *testing.T) {
	var fetches atomic.Int32
	fetch := func(context.Context) ([]api.MachineServicesMachine, error) {
		fetches.Add(1)
		// Leases far shorter than the test: the old loop renewed them every 2 s minimum.
		return []api.MachineServicesMachine{{MachineID: "m", ExpiresAt: time.Now().Add(50 * time.Millisecond)}}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changed, nudge := make(chan struct{}), make(chan struct{})
	applier := &countingServiceApplier{}
	done := make(chan struct{})
	go func() {
		refreshMachineServices(ctx, health.New("test", nil, nil), applier, fetch, changed, nudge)
		close(done)
	}()
	waitFor := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for applier.applied.Load() < want && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if got := applier.applied.Load(); got != want {
			t.Fatalf("applied %d lists, want %d", got, want)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if got := fetches.Load(); got != 0 {
		t.Fatalf("a starting daemon fetched machine services %d times beside its first inventory, want 0", got)
	}
	changed <- struct{}{}
	waitFor(1)
	time.Sleep(2500 * time.Millisecond)
	if got := fetches.Load(); got != 1 {
		t.Fatalf("an idle daemon fetched machine services %d times in 2.5 s, want 1", got)
	}
	nudge <- struct{}{}
	waitFor(2)
	cancel()
	<-done
}

// A failed service-list fetch is retried on its own with backoff (no topic, nudge or restart needed) and is
// the failing machine_services step until then.
func TestMachineServicesFailureRetriesAndReportsUntilItRecovers(t *testing.T) {
	var fetches atomic.Int32
	release := make(chan struct{})
	fetch := func(context.Context) ([]api.MachineServicesMachine, error) {
		if fetches.Add(1) == 1 {
			return nil, errors.New("server unavailable")
		}
		<-release
		return nil, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steps := health.New("test", nil, nil)
	applier := &countingServiceApplier{}
	done := make(chan struct{})
	go func() { refreshMachineServices(ctx, steps, applier, fetch, woken(), nil); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for fetches.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	failing := steps.Snapshot().Capabilities[localdaemon.StepMachineServices]
	if fetches.Load() != 2 || failing.State != health.Degraded || failing.Reason != "server unavailable" || failing.RetryAfterMs == 0 {
		t.Fatalf("after one failure: fetches=%d step=%+v, want a retry with the step failing", fetches.Load(), failing)
	}
	close(release)
	// Ready is set after the apply, so wait for the step itself.
	for steps.Snapshot().Capabilities[localdaemon.StepMachineServices].State != health.Ready && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := steps.Snapshot().Capabilities[localdaemon.StepMachineServices]; applier.applied.Load() != 1 || got.State != health.Ready {
		t.Fatalf("after the retry: applied=%d step=%+v, want ready", applier.applied.Load(), got)
	}
	cancel()
	<-done
}

// A machine that starts announces its ports one after the other: the first move is read at once, the rest together.
func TestMachineServicesBurstIsReadTwice(t *testing.T) {
	var fetches atomic.Int32
	fetch := func(context.Context) ([]api.MachineServicesMachine, error) { fetches.Add(1); return nil, nil }
	ctx, cancel := context.WithCancel(t.Context())
	changed, done := make(chan struct{}), make(chan struct{})
	go func() {
		refreshMachineServices(ctx, health.New("test", nil, nil), &countingServiceApplier{}, fetch, changed, nil)
		close(done)
	}()
	for range 10 {
		changed <- struct{}{}
		time.Sleep(20 * time.Millisecond)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("%d reads during the burst, want the first move read at once and the others waiting", got)
	}
	time.Sleep(machineServicesSpacing + 500*time.Millisecond)
	cancel()
	<-done
	if got := fetches.Load(); got != 2 {
		t.Fatalf("%d reads after ten moves in 200 ms, want 2", got)
	}
}

type failingServiceApplier struct{ err error }

func (a failingServiceApplier) ApplyServices(context.Context, []api.MachineServicesMachine) error {
	return a.err
}

// A fresh Mac's doctor said "Reading the services … failed: local machine access operation failed": the step now
// names the local access step and its cause.
func TestMachineServicesApplyFailureNamesTheLocalAccessStep(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steps := health.New("test", nil, nil)
	applier := failingServiceApplier{coordinatorOperationFailure("machine_snapshot", localAccessReason("a machine's address is outside the machine block"))}
	done := make(chan struct{})
	go func() {
		refreshMachineServices(ctx, steps, applier, func(context.Context) ([]api.MachineServicesMachine, error) { return nil, nil }, woken(), nil)
		close(done)
	}()
	want := "applying them to local machine access: the machine snapshot step failed (a machine's address is outside the machine block)"
	deadline := time.Now().Add(10 * time.Second)
	for steps.Snapshot().Capabilities[localdaemon.StepMachineServices].Reason != want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := steps.Snapshot().Capabilities[localdaemon.StepMachineServices]; got.Reason != want {
		t.Fatalf("step = %+v, want reason %q", got, want)
	}
	cancel()
	<-done
}

// flakyGuardApplier fails like a restarting machine-name service until up is set.
type flakyGuardApplier struct {
	up    atomic.Bool
	calls atomic.Int32
}

func (a *flakyGuardApplier) ApplyServices(context.Context, []api.MachineServicesMachine) error {
	a.calls.Add(1)
	if a.up.Load() {
		return nil
	}
	return coordinatorOperationFailure("guard_connect", syscall.ECONNREFUSED)
}

// A Mac's update restarts the machine-name service: the menu bar showed the refused connection as an error.
func TestMachineServicesGuardRestartIsNotAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steps := health.New("test", nil, nil)
	applier := &flakyGuardApplier{}
	done := make(chan struct{})
	go func() {
		refreshMachineServices(ctx, steps, applier, func(context.Context) ([]api.MachineServicesMachine, error) { return nil, nil }, woken(), nil)
		close(done)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for applier.calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got, reported := steps.Snapshot().Capabilities[localdaemon.StepMachineServices]; reported {
		t.Fatalf("a restarting machine-name service is reported: %+v", got)
	}
	applier.up.Store(true)
	for steps.Snapshot().Capabilities[localdaemon.StepMachineServices].State != health.Ready && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := steps.Snapshot().Capabilities[localdaemon.StepMachineServices]; got.State != health.Ready {
		t.Fatalf("after the restart: %+v, want ready", got)
	}
	cancel()
	<-done
}
