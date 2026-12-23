package tunnellease

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
)

// A temporary tunnel whose app stops must say so: the carrier probes the app after the temporary tunnel is ready
// and reports Down once the app has refused three probes, and Up when it returns.
func TestLeaseCarrierReportsAStoppedAndRestartedApp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	app, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := app.Addr().String()
	carrier, err := NewDataCarrierLeaseCarrier(DataCarrierLeaseCarrierConfig{
		Hub: hub, Identity: identity, OriginProbeInterval: 30 * time.Millisecond,
		DialOrigin: func(context.Context, LeaseTarget) (io.ReadWriteCloser, error) { return &leaseTestOrigin{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "tunnel_origin_health", Target: LeaseTarget{Scheme: "http", Address: address}}
	events := make(chan originhealth.Event, 16)
	unregister := leaseOriginReports.register(lease.ID, func(event originhealth.Event) { events <- event })
	defer unregister()
	ready := make(chan struct{})
	go func() {
		_ = carrier.Run(ctx, lease, func(Lease) error { close(ready); return nil })
	}()
	<-ready
	expect := func(state originhealth.State) originhealth.Event {
		t.Helper()
		for {
			select {
			case event := <-events:
				if event.State == state && !event.Repeat {
					return event
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no %v event", state)
			}
		}
	}
	expect(originhealth.Up)
	_ = app.Close()
	if event := expect(originhealth.Down); event.Reason != originhealth.ReasonRefused {
		t.Fatalf("down for reason %q, want refused", event.Reason)
	}
	again, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("port was taken: %v", err)
	}
	defer again.Close()
	expect(originhealth.Up)
}

// A temporary tunnel whose app is not running yet goes ready at once and reports the app down, then up
// when it starts, instead of waiting for the app (a console temporary tunnel sat at "Starting", prod
// 2026-11-10).
func TestLeaseCarrierGoesReadyBeforeItsAppStarts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	_ = reserved.Close()
	carrier, err := NewDataCarrierLeaseCarrier(DataCarrierLeaseCarrierConfig{
		Hub: hub, Identity: identity, OriginProbeInterval: 30 * time.Millisecond, OriginDialTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "tunnel_origin_not_started", Target: LeaseTarget{Scheme: "http", Address: address}}
	events := make(chan originhealth.Event, 16)
	unregister := leaseOriginReports.register(lease.ID, func(event originhealth.Event) { events <- event })
	defer unregister()
	ready := make(chan Lease, 1)
	go func() {
		_ = carrier.Run(ctx, lease, func(observed Lease) error { ready <- observed; return nil })
	}()
	select {
	case observed := <-ready:
		if observed.State != "ready" {
			t.Fatalf("state %q, want ready", observed.State)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the temporary tunnel waited for its app")
	}
	next := func() originhealth.Event {
		t.Helper()
		select {
		case event := <-events:
			return event
		case <-time.After(10 * time.Second):
			t.Fatal("no origin event")
		}
		return originhealth.Event{}
	}
	if event := next(); event.State != originhealth.Down || event.Reason != originhealth.ReasonRefused {
		t.Fatalf("first event %+v, want down (refused)", event)
	}
	app, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("port was taken: %v", err)
	}
	defer app.Close()
	for event := next(); event.State != originhealth.Up; event = next() {
	}
}

// A down report that reaches the reporter after a later up (each event runs on its own goroutine)
// is stale and does not mark a running app down.
func TestOriginReporterDropsAnEventOlderThanOneItHandled(t *testing.T) {
	recorder := &originRecorder{}
	reporter := &originReporter{send: func(ctx context.Context, up bool) error {
		_, err := recorder.ObserveLeaseOrigin(ctx, DispatchReadiness{}, Lease{}, up)
		return err
	}}
	ctx := context.Background()
	at := time.Now()
	reporter.handle(ctx, originhealth.Event{State: originhealth.Down, At: at})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Up, At: at.Add(2 * time.Second)})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Down, At: at.Add(time.Second)})
	if got := recorder.snapshot(); len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("reports %v, want [false true]", got)
	}
}

type originRecorder struct {
	mu    sync.Mutex
	calls []bool
	dispatchObserver
}

func (o *originRecorder) ObserveLeaseOrigin(_ context.Context, _ DispatchReadiness, lease Lease, up bool) (Lease, error) {
	o.mu.Lock()
	o.calls = append(o.calls, up)
	o.mu.Unlock()
	return lease, nil
}

func (o *originRecorder) snapshot() []bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]bool(nil), o.calls...)
}

// The dispatch layer sends one report per change, and a first 'up' (the readiness already
// published when the temporary tunnel became ready) is not repeated.
func TestOriginReporterSendsDownThenUpAndSkipsAnInitialUp(t *testing.T) {
	recorder := &originRecorder{}
	reporter := &originReporter{send: func(ctx context.Context, up bool) error {
		_, err := recorder.ObserveLeaseOrigin(ctx, DispatchReadiness{}, Lease{}, up)
		return err
	}}
	ctx := context.Background()
	reporter.handle(ctx, originhealth.Event{State: originhealth.Up})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Down, Reason: originhealth.ReasonRefused})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Down, Repeat: true})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Up})
	reporter.handle(ctx, originhealth.Event{State: originhealth.Up})
	got := recorder.snapshot()
	want := []bool{false, false, true}
	if len(got) != len(want) {
		t.Fatalf("reports %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("reports %v, want %v", got, want)
		}
	}
}

// The origin report is a readiness POST whose origin_state is down (and ready again later),
// signed like the creation readiness and carrying the lease's current ETag.
func TestObserveLeaseOriginPostsTheOriginStateAndReturnsTheCanonicalLease(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	lease := testDispatchRequest(t, now).Lease()
	for _, tc := range []struct {
		up         bool
		wantOrigin string
		wantState  string
		wantServer string
	}{{false, "down", "origin_unavailable", "unavailable"}, {true, "ready", "ready", "ready"}} {
		proofs := &readinessProofSource{t: t, operation: "operation_origin_1", path: "/v1/tunnels/prv_dispatch_1/readiness"}
		transport := readinessRoundTripper(func(request *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(request.Body)
			if !strings.Contains(string(body), `"origin_state":"`+tc.wantOrigin+`"`) || !strings.Contains(string(body), `"allocation_state":"ready"`) || request.Header.Get("If-Match") != lease.ETag || request.Header.Get("Idempotency-Key") != "operation_origin_1" {
				t.Fatalf("origin report up=%v body=%s headers=%v", tc.up, body, request.Header)
			}
			reply := lease
			reply.State, reply.AllocationState, reply.EdgeState, reply.OriginState = tc.wantState, "ready", "ready", tc.wantServer
			reply.ETag, reply.Generation = "", 0
			encoded, _ := json.Marshal(map[string]any{"data": LeaseToAPI(reply)})
			headers := make(http.Header)
			headers.Set("ETag", formatLeaseETag(lease.ID, 2))
			return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(strings.NewReader(string(encoded)))}, nil
		})
		observer, err := NewHTTPDispatchReadinessObserver(HTTPDispatchReadinessObserverConfig{ControlURL: "https://api.example.test", AllowedHosts: []string{"api.example.test"}, Identities: readinessTokenSource("machine-identity"), Proofs: proofs, Transport: transport})
		if err != nil {
			t.Fatal(err)
		}
		updated, err := observer.ObserveLeaseOrigin(context.Background(), DispatchReadiness{OperationID: "operation_origin_1", IdempotencyKey: "operation_origin_1", RequestID: "request_origin_1", CorrelationID: "correlation_dispatch_1"}, lease, tc.up)
		if err != nil || updated.State != tc.wantState || updated.Generation != 2 {
			t.Fatalf("up=%v updated=%+v err=%v", tc.up, updated, err)
		}
	}
}

type originMetadataRecorder struct {
	dispatchObserver
	metadata DispatchReadiness
}

func (o *originMetadataRecorder) ObserveLeaseOrigin(_ context.Context, metadata DispatchReadiness, lease Lease, _ bool) (Lease, error) {
	o.metadata = metadata
	return lease, nil
}

// The server only accepts a machine's readiness report for the lease's create operation, so an
// origin report must carry that operation (a fresh one is refused and the app's state never shows).
func TestOriginReportCarriesTheLeasesCreateOperation(t *testing.T) {
	recorder := &originMetadataRecorder{}
	creation := DispatchReadiness{OperationID: "operation_dispatch_1", IdempotencyKey: "operation_dispatch_1", RequestID: "request_dispatch_1", CorrelationID: "correlation_dispatch_1"}
	carrier := &readinessCarrier{observer: recorder, readiness: creation}
	lease := Lease{ID: "prv_dispatch_1"}
	if err := carrier.reportOrigin(context.Background(), func() Lease { return lease }, nil, false); err != nil {
		t.Fatal(err)
	}
	got := recorder.metadata
	if got.OperationID != creation.OperationID || got.IdempotencyKey != creation.IdempotencyKey || got.CorrelationID != creation.CorrelationID {
		t.Fatalf("origin report used %+v, want the creation operation %+v", got, creation)
	}
	if got.RequestID == "" || got.RequestID == creation.RequestID {
		t.Fatalf("origin report request id %q must be new", got.RequestID)
	}
}
