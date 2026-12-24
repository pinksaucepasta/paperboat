package runtime

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

type countingRouteSource struct{ pulls atomic.Int32 }

func (s *countingRouteSource) DesiredRouteSnapshot(context.Context, string, string) (control.RouteSnapshot, error) {
	s.pulls.Add(1)
	return control.RouteSnapshot{Complete: true}, nil
}

func (s *countingRouteSource) DesiredRoutes(context.Context, string) ([]control.RouteAssignment, error) {
	s.pulls.Add(1)
	return nil, nil
}

// A tunnel change the server reports reconciles the RouteWorker at once, not at its control interval, once per change.
// The request is held by the server: the first asks for the cursor at once, the next ones wait, and an answer naming
// routes is handed to OnTunnelsChanged once.
func TestTunnelChangeWakesRouteWorker(t *testing.T) {
	answers := make(chan runtimewire.TunnelChanges)
	var mu sync.Mutex
	var sinces []string
	var waits []time.Duration
	source := &runtimeSourceFake{}
	source.tunnelChanges = func(ctx context.Context, since string, wait time.Duration) (runtimewire.TunnelChanges, error) {
		mu.Lock()
		sinces, waits = append(sinces, since), append(waits, wait)
		mu.Unlock()
		if since == "" {
			return runtimewire.TunnelChanges{Cursor: "c0"}, nil
		}
		select {
		case changes := <-answers:
			return changes, nil
		case <-ctx.Done():
			return runtimewire.TunnelChanges{}, ctx.Err()
		}
	}
	asked := func() int { mu.Lock(); defer mu.Unlock(); return len(sinces) }
	runtimeRoute := runtimeAdmission(t)
	epoch := runtimeRoute.Binding.EdgeProcessEpoch
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: runtimeRoute.Binding.EdgeNodeID, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	wake := make(chan struct{}, 1)
	var told []runtimewire.TunnelChanges
	carrier := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: runtimeRoutes(t, epoch),
		Interval: time.Minute, ChangesInterval: 5 * time.Millisecond, Timeout: time.Second,
		OnTunnelsChanged: func(changed runtimewire.TunnelChanges) {
			mu.Lock()
			told = append(told, changed)
			mu.Unlock()
			select {
			case wake <- struct{}{}:
			default:
			}
		}}
	routes := &countingRouteSource{}
	registry := route.NewRegistry("")
	t.Cleanup(func() { _ = registry.Close() })
	state := node.New("edge_1")
	state.MarkReady()
	worker := &RouteWorker{Registry: registry, Source: routes, State: state, NodeID: "edge_1", ProcessEpoch: "edge_epoch_1",
		TunnelWake: wake, Interval: time.Minute, DrainTimeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = worker.Shutdown(context.Background()) }()
	if err := carrier.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = carrier.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return asked() == 2 })
	if p := routes.pulls.Load(); p != 1 {
		t.Fatalf("with no change: %d route pulls, want the start pull", p)
	}
	for i, id := range []string{"rte_one_default", "rte_two_default"} {
		started := time.Now()
		answers <- runtimewire.TunnelChanges{Cursor: fmt.Sprintf("c%d", i+1), RouteIDs: []string{id}}
		waitRuntime(t, func() bool { return routes.pulls.Load() == int32(i+2) })
		if took := time.Since(started); took > 10*time.Second {
			t.Fatalf("route pull %v after the change, want at once", took)
		}
		waitRuntime(t, func() bool { return asked() == i+3 })
		mu.Lock()
		if len(told) != i+1 || fmt.Sprint(told[i].RouteIDs) != fmt.Sprint([]string{id}) {
			t.Fatalf("after change %d: told %+v", i+1, told)
		}
		mu.Unlock()
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(sinces) != "[ c0 c1 c2]" || waits[0] != 0 || waits[1] != tunnelChangesWait || waits[2] != tunnelChangesWait {
		t.Fatalf("requests since %q waiting %v", sinces, waits)
	}
}

// A failed tunnel change request is not repeated before the worker's interval: a failing server sees one request, not
// twenty a second.
func TestTunnelChangeWatchBacksOffAfterAnError(t *testing.T) {
	var asked atomic.Int32
	source := &runtimeSourceFake{}
	source.tunnelChanges = func(context.Context, string, time.Duration) (runtimewire.TunnelChanges, error) {
		asked.Add(1)
		return runtimewire.TunnelChanges{}, control.ErrControlUnavailable
	}
	runtimeRoute := runtimeAdmission(t)
	epoch := runtimeRoute.Binding.EdgeProcessEpoch
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: runtimeRoute.Binding.EdgeNodeID, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: runtimeRoutes(t, epoch), Interval: time.Minute,
		ChangesInterval: 5 * time.Millisecond, Timeout: time.Second,
		OnTunnelsChanged: func(runtimewire.TunnelChanges) { t.Error("a failed request reported a change") }}
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return asked.Load() == 1 })
	time.Sleep(500 * time.Millisecond)
	if n := asked.Load(); n != 1 {
		t.Fatalf("%d tunnel change requests in 500 ms against a failing server, want 1", n)
	}
}
