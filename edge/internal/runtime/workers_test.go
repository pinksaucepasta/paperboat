package runtime

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/edge/internal/testedge"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

type routeSourceFunc func(context.Context, string) ([]control.RouteAssignment, error)

func (f routeSourceFunc) DesiredRoutes(ctx context.Context, nodeID string) ([]control.RouteAssignment, error) {
	return f(ctx, nodeID)
}

func testNodeRegistration(t *testing.T, nodeID, epoch string) control.NodeRegistration {
	t.Helper()
	trust, err := newTestProcessCarrierServerTrust(nodeID, epoch, "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return control.NodeRegistration{NodeID: nodeID, ProcessEpoch: epoch, CarrierEndpoint: control.ConnectorEndpoint{Host: "edge.example.test", TCPPort: 7272, QUICPort: 7273}, CarrierServerSPKISHA256: trust.SPKISHA256, CarrierServerCertificateChainPEM: trust.CertificateChainPEM}
}

type routeObserver struct {
	observations []control.RouteObservation
	nodeID       string
	err          error
}

func (o *routeObserver) ObserveRoutes(_ context.Context, nodeID string, observations []control.RouteObservation) error {
	o.nodeID = nodeID
	o.observations = append([]control.RouteObservation(nil), observations...)
	return o.err
}

type toggledRouteSource struct {
	mu     sync.Mutex
	err    error
	called chan struct{}
}

func (s *toggledRouteSource) DesiredRoutes(context.Context, string) ([]control.RouteAssignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.called != nil {
		s.called <- struct{}{}
	}
	return nil, s.err
}

func TestUsageWorkerRetriesAndFlushesOnShutdown(t *testing.T) {
	queue, _ := usage.NewQueue(2, 1024)
	report := usage.Report{OperationID: "op_1", Key: usage.Key{Node: "n", Epoch: "e", Environment: "env", Route: "r", Revision: 1, Direction: "egress"}, Bytes: 10, Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}, Payload: []byte("test")}
	if err := queue.Enqueue(report); err != nil {
		t.Fatal(err)
	}
	sink := &usageSink{failures: 1, signal: make(chan struct{}, 2)}
	pulse := make(chan time.Time, 2)
	worker := &UsageWorker{Queue: queue, Sink: sink, Pulse: pulse}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pulse <- time.Unix(3, 0)
	select {
	case <-sink.signal:
	case <-time.After(time.Second):
		t.Fatal("worker did not attempt delivery")
	}
	waitForUsageWorkerError(t, worker, true)
	pulse <- time.Unix(4, 0)
	select {
	case <-sink.signal:
	case <-time.After(time.Second):
		t.Fatal("worker did not retry delivery")
	}
	waitForUsageWorkerError(t, worker, false)
	if err := worker.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	calls := sink.calls
	sink.mu.Unlock()
	if queue.Len() != 0 || calls != 2 {
		t.Fatalf("queue=%d calls=%d", queue.Len(), calls)
	}
}

func waitForUsageWorkerError(t *testing.T, worker *UsageWorker, wantError bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		err := worker.LastError()
		if (err != nil) == wantError {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery error state: got %v, want error=%t", err, wantError)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestUsageWorkerPersistsAfterAcknowledgement(t *testing.T) {
	queue, _ := usage.NewQueue(2, 1024)
	if err := queue.Enqueue(usage.Report{OperationID: "op_persist", Key: usage.Key{Node: "n", Epoch: "e", Environment: "env", Route: "r", Revision: 1, Direction: "egress"}, Bytes: 1, Payload: []byte("signed")}); err != nil {
		t.Fatal(err)
	}
	persisted := 0
	worker := &UsageWorker{Queue: queue, Sink: &usageSink{}, Persist: func() error { persisted++; return nil }}
	if _, delivered, err := worker.deliver(context.Background()); err != nil || !delivered {
		t.Fatalf("deliver = delivered:%v err:%v", delivered, err)
	}
	if persisted != 1 || queue.Len() != 0 {
		t.Fatalf("persisted=%d queue=%d", persisted, queue.Len())
	}
}

// Reports that arrive leave nothing to write down; one that does not is written before the next, and its delivery is
// written too, so a restart neither loses it nor sends it again.
func TestUsageWorkerWritesOnlyWhatARestartWouldMiss(t *testing.T) {
	_, private, _ := ed25519.GenerateKey(nil)
	queue, _ := usage.NewQueue(8, 1<<20)
	meter := &usage.Meter{Node: "edge", Epoch: "epoch", Counters: usage.NewCounters(), Queue: queue, KeyID: "k", PrivateKey: private}
	sink, persisted := &usageSink{}, 0
	worker := &UsageWorker{Queue: queue, Sink: sink, Prepare: meter, Persist: func() error { persisted++; return nil }}
	step := func(fail int, wantPersisted, wantQueued int) {
		t.Helper()
		sink.failures = fail
		if err := meter.Record("env", "route", 1, 100, 0, ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := worker.deliver(context.Background()); (err != nil) != (fail > 0) {
			t.Fatal(err)
		}
		if persisted != wantPersisted || queue.Len() != wantQueued {
			t.Fatalf("persisted=%d queued=%d, want %d and %d", persisted, queue.Len(), wantPersisted, wantQueued)
		}
	}
	step(0, 0, 0)
	step(0, 0, 0)
	step(1, 1, 1) // the control plane did not answer: the report is on disk
	step(0, 2, 0) // delivered: the disk no longer holds it
	step(0, 2, 0)
}

// A full queue (the meter refuses new streams at this size) must drain in a few ticks, not
// one report per tick: 4096 reports at one per 250 ms tick took 17 minutes and an outage.
func TestUsageWorkerDrainsAFullQueueInFewTicks(t *testing.T) {
	const reports = 4096
	queue, _ := usage.NewQueue(reports, 1<<20)
	for i := 0; i < reports; i++ {
		id := fmt.Sprintf("op_%d", i)
		if err := queue.Enqueue(usage.Report{OperationID: id, Key: usage.Key{Node: "n", Epoch: "e", Environment: "env", Route: id, Revision: 1, Direction: "egress"}, Bytes: 1, Payload: []byte("signed")}); err != nil {
			t.Fatal(err)
		}
	}
	sink := &usageSink{}
	persisted := 0
	worker := &UsageWorker{Queue: queue, Sink: sink, Persist: func() error { persisted++; return nil }}
	ticks := 0
	for queue.Len() > 0 && ticks < reports/usageBatchLimit {
		ticks++
		if _, _, err := worker.deliver(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if queue.Len() != 0 || sink.calls != reports || persisted != reports/usagePersistEvery {
		t.Fatalf("queue=%d calls=%d persisted=%d (want one per %d reports) ticks=%d", queue.Len(), sink.calls, persisted, usagePersistEvery, ticks)
	}
}

type usageSink struct {
	mu       sync.Mutex
	calls    int
	failures int
	signal   chan struct{}
}

func (s *usageSink) ReportUsage(context.Context, control.UsageReport) (control.UsageResult, error) {
	s.mu.Lock()
	s.calls++
	if s.signal != nil {
		s.signal <- struct{}{}
	}
	if s.failures > 0 {
		s.failures--
		s.mu.Unlock()
		return control.UsageResult{}, errors.New("uncertain")
	}
	s.mu.Unlock()
	return control.UsageResult{Delta: 10}, nil
}

func TestNodeWorkerReportsReadyAndDrain(t *testing.T) {
	state := node.New("edge")
	state.MarkReady()
	manager, _ := node.NewManager(state)
	fake := testedge.New()
	pulse := make(chan time.Time, 1)
	now := time.Unix(10, 0)
	worker := &NodeWorker{Manager: manager, Sink: fake, Registration: testNodeRegistration(t, "edge", "process"), Pulse: pulse, Now: func() time.Time { return now }}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if observation, _ := fake.Node("edge"); !observation.Ready {
		t.Fatalf("initial = %+v", observation)
	}
	state.BeginDrain(now.Add(time.Minute))
	if err := worker.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if observation, _ := fake.Node("edge"); observation.Ready || !observation.Draining {
		t.Fatalf("final = %+v", observation)
	}
}

// observedHeartbeats records every heartbeat an edge sends.
type observedHeartbeats struct {
	control.NodeSink
	mu   sync.Mutex
	seen []control.NodeObservation
}

func (o *observedHeartbeats) Heartbeat(ctx context.Context, observation control.NodeObservation) (control.NodeAnswer, error) {
	o.mu.Lock()
	o.seen = append(o.seen, observation)
	o.mu.Unlock()
	return o.NodeSink.Heartbeat(ctx, observation)
}

// The references of the error pages an edge showed visitors ride the next heartbeat once, then are forgotten.
func TestNodeWorkerHeartbeatCarriesErrorPageReferencesOnce(t *testing.T) {
	telemetry.TakeErrorPages()
	state := node.New("edge")
	state.MarkReady()
	manager, _ := node.NewManager(state)
	sink := &observedHeartbeats{NodeSink: testedge.New()}
	pulse := make(chan time.Time)
	worker := &NodeWorker{Manager: manager, Sink: sink, Registration: testNodeRegistration(t, "edge", "process"), Pulse: pulse, Now: func() time.Time { return time.Unix(10, 0) }}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer worker.Shutdown(context.Background())
	reference := "support_11111111-2222-4333-8444-555555555555"
	telemetry.NoteErrorPage(reference, 502)
	pulse <- time.Unix(11, 0)
	pulse <- time.Unix(12, 0) // accepted only once the first heartbeat is done
	sink.mu.Lock()
	defer sink.mu.Unlock()
	carried := 0
	for _, observation := range sink.seen {
		for _, page := range observation.ErrorPages {
			if page.Reference == reference && page.Status == 502 {
				carried++
			}
		}
	}
	if carried != 1 {
		t.Fatalf("the reference rode %d heartbeats, want 1: %+v", carried, sink.seen)
	}
}

// Every heartbeat carries the edge's report (version, CPU, memory, bytes); without a supplier it carries none.
func TestNodeWorkerHeartbeatCarriesTheNodeMetricsReport(t *testing.T) {
	state := node.New("edge")
	state.MarkReady()
	manager, _ := node.NewManager(state)
	sink := &observedHeartbeats{NodeSink: testedge.New()}
	pulse := make(chan time.Time)
	var sampled atomic.Int32
	worker := &NodeWorker{Manager: manager, Sink: sink, Registration: testNodeRegistration(t, "edge", "process"), Pulse: pulse, Now: func() time.Time { return time.Unix(10, 0) },
		Metrics: func(at time.Time) *nodemetrics.Report {
			sampled.Add(1)
			return &nodemetrics.Report{Version: "dev-edge", CPUPercent: 12.5, RSSBytes: 64 << 20, BytesIn: 100, BytesOut: 200}
		}}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer worker.Shutdown(context.Background())
	pulse <- time.Unix(11, 0)
	pulse <- time.Unix(12, 0) // accepted only once the previous heartbeat is done
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.seen) == 0 {
		t.Fatal("no heartbeat was sent")
	}
	// The registration's own first heartbeat is built by the manager; every heartbeat the worker sends carries the report.
	last := sink.seen[len(sink.seen)-1]
	if m := last.Metrics; m == nil || m.Version != "dev-edge" || m.CPUPercent != 12.5 || m.BytesIn != 100 || m.BytesOut != 200 || m.Validate() != nil {
		t.Fatalf("heartbeat metrics = %+v", last.Metrics)
	}
	raw, _ := json.Marshal(last)
	if !strings.Contains(string(raw), `"metrics":{"version":"dev-edge"`) {
		t.Fatalf("metrics are not on the wire: %s", raw)
	}
	if sampled.Load() == 0 {
		t.Fatal("the report supplier was never called")
	}
}

func TestNodeObservationWithoutMetricsOmitsTheField(t *testing.T) {
	raw, _ := json.Marshal(control.NodeObservation{NodeID: "edge", ProcessEpoch: "p"})
	if strings.Contains(string(raw), "metrics") {
		t.Fatalf("an observation without metrics sent the field: %s", raw)
	}
}

func TestWorkersStopWhenPulseCloses(t *testing.T) {
	queue, _ := usage.NewQueue(1, 1024)
	pulse := make(chan time.Time)
	worker := &UsageWorker{Queue: queue, Sink: &usageSink{}, Pulse: pulse}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(pulse)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := worker.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	state := node.New("edge")
	state.MarkReady()
	manager, _ := node.NewManager(state)
	nodePulse := make(chan time.Time)
	fake := testedge.New()
	nodeWorker := &NodeWorker{Manager: manager, Sink: fake, Registration: testNodeRegistration(t, "edge", "p"), Pulse: nodePulse}
	if err := nodeWorker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(nodePulse)
	if err := nodeWorker.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRouteWorkerReplacesAuthoritativeSnapshotAtomically(t *testing.T) {
	registry := route.NewRegistry("preview.example.test", "example.test")
	state := node.New("edge")
	state.MarkReady()
	fake := testedge.New()
	if err := fake.SetRoute(control.RouteAssignment{RouteID: "route", Revision: 2, Environment: "env", Generation: 1, NodeID: "edge", Kind: "runtime_https_wss", PublicHost: "app.example.test", TargetHost: "127.0.0.1", TargetPort: 8080}); err != nil {
		t.Fatal(err)
	}
	pulse := make(chan time.Time, 1)
	observer := &routeObserver{}
	worker := &RouteWorker{Registry: registry, Source: fake, Observer: observer, State: state, NodeID: "edge", Pulse: pulse}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if attachment, ok := registry.Get("route"); !ok || attachment.Revision != 2 {
		t.Fatalf("attachment = %+v, present=%v", attachment, ok)
	}
	if observer.nodeID != "edge" || len(observer.observations) != 1 || observer.observations[0].RouteRevision != 2 || observer.observations[0].ConnectorGeneration != 1 {
		t.Fatalf("observations = %#v", observer.observations)
	}
	close(pulse)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := worker.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRouteWorkerRejectsForeignNodeSnapshot(t *testing.T) {
	registry := route.NewRegistry("preview.example.test", "example.test")
	state := node.New("edge")
	state.MarkReady()
	current := route.Attachment{ID: "route", Revision: 1, Environment: "env", Node: "edge", Generation: 1, Host: "app.example.test", Target: "127.0.0.1:8080", Kind: route.HelperHTTPSWSS}
	if _, err := registry.Attach(current); err != nil {
		t.Fatal(err)
	}
	worker := &RouteWorker{Registry: registry, Source: routeSourceFunc(func(context.Context, string) ([]control.RouteAssignment, error) {
		return []control.RouteAssignment{{RouteID: "replacement", Revision: 2, Environment: "env", Generation: 2, NodeID: "other", Kind: "runtime_https_wss", PublicHost: "other.example.test", TargetHost: "127.0.0.1", TargetPort: 8081}}, nil
	}), State: state, NodeID: "edge", Pulse: make(chan time.Time, 1)}
	if err := worker.Start(context.Background()); err == nil {
		t.Fatal("foreign snapshot accepted")
	}
	if got, ok := registry.Get(current.ID); !ok || got != current {
		t.Fatalf("registry mutated: %+v, present=%v", got, ok)
	}
}

func TestRouteWorkerExposesAndClearsRefreshError(t *testing.T) {
	state := node.New("edge")
	state.MarkReady()
	source := &toggledRouteSource{err: errors.New("control unavailable"), called: make(chan struct{}, 4)}
	pulse := make(chan time.Time, 1)
	worker := &RouteWorker{Registry: route.NewRegistry("preview.example.test", "example.test"), Source: source, State: state, NodeID: "edge", Pulse: pulse}
	if err := worker.Start(context.Background()); err == nil {
		t.Fatal("initial unavailable source accepted")
	}
	<-source.called
	// Start errors are returned synchronously; a running worker records refresh errors.
	source.mu.Lock()
	source.err = nil
	source.mu.Unlock()
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-source.called
	source.mu.Lock()
	source.err = errors.New("temporary failure")
	source.mu.Unlock()
	pulse <- time.Now()
	<-source.called
	waitForRouteWorkerState(t, worker, state, true, false)
	source.mu.Lock()
	source.err = nil
	source.mu.Unlock()
	pulse <- time.Now()
	<-source.called
	waitForRouteWorkerState(t, worker, state, false, true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := worker.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func waitForRouteWorkerState(t *testing.T, worker *RouteWorker, state *node.State, wantError, wantReady bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		err := worker.LastError()
		ready := state.Snapshot().Ready
		if (err != nil) == wantError && ready == wantReady {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("route worker state: error=%v ready=%t, want error=%t ready=%t", err, ready, wantError, wantReady)
		}
		time.Sleep(time.Millisecond)
	}
}

// A reconcile cut by the worker's own shutdown is not a control failure; one on a live worker still is.
func TestRouteReconcileFailureIsNotReportedAfterShutdownStarted(t *testing.T) {
	failure := errors.New("control request failed")
	live, cancel := context.WithCancel(context.Background())
	if !reportRouteReconcileFailure(live, failure, false) {
		t.Fatal("a failure on a live worker was not reported")
	}
	if reportRouteReconcileFailure(live, failure, true) {
		t.Fatal("a failure after the handover release (quiet, context still live) was reported")
	}
	cancel()
	if reportRouteReconcileFailure(live, failure, false) {
		t.Fatal("a failure after the worker's shutdown started was reported")
	}
	if reportRouteReconcileFailure(context.Background(), nil, false) {
		t.Fatal("no error was reported as a failure")
	}
}

type poisonHeadSink struct{ delivered []string }

func (s *poisonHeadSink) ReportUsage(_ context.Context, report control.UsageReport) (control.UsageResult, error) {
	if report.OperationID == "op_poison" {
		return control.UsageResult{}, &control.RequestFailure{Path: "/v1/edge/usage-reports", Status: http.StatusBadRequest, Err: control.ErrControlUnavailable}
	}
	s.delivered = append(s.delivered, report.OperationID)
	return control.UsageResult{Disposition: "accounted"}, nil
}

// One report the server refuses for good at the head of the queue must not stop the same tick's later reports.
func TestUsageWorkerDeliversThePastARefusedReportInTheSameTick(t *testing.T) {
	queue, _ := usage.NewQueue(4, 1024)
	for _, id := range []string{"op_poison", "op_a", "op_b"} {
		if err := queue.Enqueue(usage.Report{OperationID: id, Key: usage.Key{Node: "n", Epoch: "e", Environment: "env", Route: id, Revision: 1, Direction: "egress"}, Bytes: 1, Payload: []byte("signed")}); err != nil {
			t.Fatal(err)
		}
	}
	sink := &poisonHeadSink{}
	worker := &UsageWorker{Queue: queue, Sink: sink}
	if _, delivered, err := worker.deliver(context.Background()); !delivered || !errors.Is(err, control.ErrUsageRefused) {
		t.Fatalf("deliver = delivered:%v err:%v", delivered, err)
	}
	if queue.Len() != 0 || len(sink.delivered) != 2 || len(queue.DeadLetters()) != 1 {
		t.Fatalf("queue=%d delivered=%v dead=%d", queue.Len(), sink.delivered, len(queue.DeadLetters()))
	}
}

// refusingNodeSink accepts registration until refuse is set, then refuses it (409, control.ErrNodeRefused); a heartbeat
// after the refusal is stale, so the worker registers again.
type refusingNodeSink struct {
	mu                    sync.Mutex
	refuse                bool
	registers, heartbeats int
}

func (s *refusingNodeSink) RegisterNode(context.Context, control.NodeRegistration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registers++
	if s.refuse {
		return control.ErrNodeRefused
	}
	return nil
}

func (s *refusingNodeSink) Heartbeat(context.Context, control.NodeObservation) (control.NodeAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heartbeats++
	if s.refuse {
		return control.NodeAnswer{}, control.ErrNodeObservationStale
	}
	return control.NodeAnswer{}, nil
}

func (s *refusingNodeSink) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registers, s.heartbeats
}

// A node the control plane refuses (retired, region disabled, endpoint changed) backs off, one interval doubling up to
// an hour, instead of registering again every interval; a refusal that ends (a claim completing just after the runtime
// started) is picked up on the next try, without a restart.
func TestNodeWorkerBacksOffWhileRegistrationRefused(t *testing.T) {
	newWorker := func(sink *refusingNodeSink, pulse chan time.Time) *NodeWorker {
		manager, _ := node.NewManager(node.New("edge"))
		return &NodeWorker{Manager: manager, Sink: sink, Registration: testNodeRegistration(t, "edge", "process"), Pulse: pulse, Interval: 30 * time.Second, Now: func() time.Time { return time.Unix(10, 0) }}
	}
	want := func(name string, sink *refusingNodeSink, registers, heartbeats int) {
		t.Helper()
		if r, h := sink.counts(); r != registers || h != heartbeats {
			t.Fatalf("%s: %d registrations, %d heartbeats, want %d and %d", name, r, h, registers, heartbeats)
		}
	}

	atStart := &refusingNodeSink{refuse: true}
	pulse := make(chan time.Time)
	worker := newWorker(atStart, pulse)
	if err := worker.Start(context.Background()); err != nil {
		t.Fatalf("start of a refused node = %v, want it to stay up", err)
	}
	if !errors.Is(worker.LastError(), control.ErrNodeRefused) {
		t.Fatalf("refused at start: last error %v", worker.LastError())
	}
	pulse <- time.Unix(20, 0) // within the first wait (one interval): nothing sent
	pulse <- time.Unix(30, 0)
	want("refused at start, waiting", atStart, 1, 0)
	atStart.mu.Lock()
	atStart.refuse = false
	atStart.mu.Unlock()
	pulse <- time.Unix(41, 0) // the wait is over and the claim completed: the node is back
	if err := worker.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	want("accepted after the wait", atStart, 1, 2) // the heartbeat at 41 and the one Shutdown sends
	if err := worker.LastError(); err != nil {
		t.Fatalf("accepted after the wait: last error %v", err)
	}

	// A node still refused when it stops sends no final heartbeat: it is not registered, and the 409 would make every
	// stop of a held-out edge a shutdown error.
	stillRefused := &refusingNodeSink{refuse: true}
	worker = newWorker(stillRefused, make(chan time.Time))
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := worker.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown of a refused node = %v", err)
	}
	want("shutdown while refused", stillRefused, 1, 0)

	whileRunning := &refusingNodeSink{}
	pulse = make(chan time.Time)
	worker = newWorker(whileRunning, pulse)
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer worker.Shutdown(context.Background())
	whileRunning.mu.Lock()
	whileRunning.refuse = true
	whileRunning.mu.Unlock()
	pulse <- time.Unix(11, 0) // stale heartbeat, refused registration: wait 30 s
	pulse <- time.Unix(40, 0)
	want("first refusal", whileRunning, 2, 2)
	pulse <- time.Unix(41, 0) // asked again, refused again: wait 60 s
	pulse <- time.Unix(100, 0)
	want("second refusal", whileRunning, 3, 3)
	if !errors.Is(worker.LastError(), control.ErrNodeRefused) {
		t.Fatalf("refused while running: last error %v", worker.LastError())
	}
}

type refusedCredentialSink struct {
	refusingNodeSink
	accepted atomic.Bool
}

func (s *refusedCredentialSink) Heartbeat(ctx context.Context, observation control.NodeObservation) (control.NodeAnswer, error) {
	answer, err := s.refusingNodeSink.Heartbeat(ctx, observation)
	if !s.accepted.Load() {
		err = &control.RequestFailure{Err: control.ErrControlUnavailable, Cause: control.ErrCredentialRefused}
	}
	return answer, err
}

// A refused credential is asked about less and less often, but at least every maxCredentialWait: every other request of
// the edge waits for the heartbeat that is accepted again.
func TestNodeWorkerAsksSoonAfterARefusedCredential(t *testing.T) {
	manager, _ := node.NewManager(node.New("edge"))
	sink, pulse := &refusedCredentialSink{}, make(chan time.Time)
	sink.accepted.Store(true)
	worker := &NodeWorker{Manager: manager, Sink: sink, Registration: testNodeRegistration(t, "edge", "process"), Pulse: pulse, Interval: 5 * time.Second, Now: func() time.Time { return time.Unix(0, 0) }}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink.accepted.Store(false)
	second := int64(0)
	run := func(seconds int) int {
		_, before := sink.counts()
		for range seconds / 5 {
			second += 5
			pulse <- time.Unix(second, 0)
		}
		pulse <- time.Unix(second, 0) // the pass before is over; this one is inside its wait
		_, after := sink.counts()
		return after - before
	}
	if got := run(65); got != 4 { // at 5, 10, 20 and 40 s
		t.Fatalf("%d heartbeats in the first 65 s, want 4", got)
	}
	if got := run(600); got != 20 {
		t.Fatalf("%d heartbeats in ten minutes, want one every 30 s", got)
	}
	sink.accepted.Store(true)
	run(30)
	if err := worker.LastError(); err != nil {
		t.Fatalf("accepted again: %v", err)
	}
	if err := worker.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
