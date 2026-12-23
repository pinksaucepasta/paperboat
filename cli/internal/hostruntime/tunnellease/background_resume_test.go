package tunnellease

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type resumeResolver struct {
	mu       sync.Mutex
	requests []DispatchRequest
	started  chan struct{}
}

func (r *resumeResolver) ResolveLeaseCarrier(_ context.Context, request DispatchRequest) (Carrier, error) {
	r.mu.Lock()
	r.requests = append(r.requests, request)
	r.mu.Unlock()
	return &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, _ Lease, _ func(Lease) error) error {
		select {
		case r.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}}, nil
}

// runtimeRun is one run of the host runtime: its own owner registry, lease manager and dispatcher.
type runtimeRun struct {
	registry *RuntimeOwnerSessionRegistry
	owners   *OwnerSessionLeaseManager
	manager  *DispatchManager
	leases   *sessionLeaseClient
	resolver *resumeResolver
	stop     func()
}

func startRuntimeRun(t *testing.T, store *BackgroundStore, bootID string, now time.Time, current func(context.Context, Lease) (Lease, error)) *runtimeRun {
	t.Helper()
	runtimeDone := make(chan struct{})
	registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{AccountID: "account_1", MachineID: "machine_1", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	owners, err := NewOwnerSessionLeaseManager(OwnerSessionLeaseManagerConfig{MachineID: "machine_1", ControlToken: "control_secret", Registry: registry, TTL: 10 * time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	run := &runtimeRun{registry: registry, owners: owners, leases: &sessionLeaseClient{}, resolver: &resumeResolver{started: make(chan struct{}, 4)}}
	run.manager, err = NewDispatchManager(DispatchManagerConfig{
		MachineID: "machine_1", Owners: registry, Leases: run.leases, Carriers: run.resolver, Readiness: &dispatchObserver{},
		Now:        func() time.Time { return now },
		Background: &BackgroundResume{Store: store, OSBootID: bootID, IsBackground: owners.IsBackground, Current: current},
	})
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	run.stop = func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = run.manager.Shutdown(ctx)
			_ = owners.Close()
			_ = registry.Close()
			close(runtimeDone)
		})
	}
	t.Cleanup(run.stop)
	return run
}

// dispatchLocal dispatches a temporary tunnel owned by a local lease, handed to the runtime when background.
func (r *runtimeRun) dispatchLocal(t *testing.T, now time.Time, background bool) DispatchRequest {
	t.Helper()
	request := testDispatchRequest(t, now)
	deadline := now.Add(30 * time.Minute)
	lease := OwnerSessionLeaseRequest{Target: leaseTarget(request.Target)}
	if background {
		lease.Background, lease.ExpiresAt = true, &deadline
	}
	local, err := r.owners.Acquire(lease, "local_acquire")
	if err != nil {
		t.Fatal(err)
	}
	request.OwnerSessionID, request.OwnerSessionKind = local.OwnerSessionID, OwnerSessionLocalLease
	request.UserDeadline, request.LeaseDeadline = &deadline, deadline
	if request.RequestHash, err = request.ComputeRequestHash(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.manager.Dispatch(context.Background(), testDispatchAuthorization(request, now), request); err != nil {
		t.Fatal(err)
	}
	return request
}

func (r *runtimeRun) stoppedLeases() int {
	r.leases.mu.Lock()
	defer r.leases.mu.Unlock()
	return len(r.leases.stopLeases)
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func serverLease(request DispatchRequest, generation int64, state string) func(context.Context, Lease) (Lease, error) {
	return func(_ context.Context, stored Lease) (Lease, error) {
		lease := stored
		lease.Generation, lease.ETag, lease.State = generation, formatLeaseETag(stored.ID, generation), state
		lease.AllocationState, lease.EdgeState, lease.OriginState = "ready", "ready", "ready"
		return lease, nil
	}
}

func TestBackgroundLeaseResumesWithTheSameLeaseAfterAHostRuntimeRestart(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "tunnel", "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, true)
	<-first.resolver.started

	first.stop()
	if first.stoppedLeases() != 0 {
		t.Fatalf("shutdown stopped the background lease %d times", first.stoppedLeases())
	}
	records, err := store.Load()
	if err != nil || len(records) != 1 || records[0].Request.TunnelID != request.TunnelID {
		t.Fatalf("records=%+v err=%v", records, err)
	}

	second := startRuntimeRun(t, store, "boot_1", now, serverLease(request, 4, "ready"))
	second.manager.RestoreBackground(context.Background())
	<-second.resolver.started
	second.resolver.mu.Lock()
	resumed := second.resolver.requests[0]
	second.resolver.mu.Unlock()
	if resumed.TunnelID != request.TunnelID || resumed.OperationID != request.OperationID || resumed.Endpoint != request.Endpoint || resumed.ExpectedGeneration != 4 {
		t.Fatalf("resumed %+v from %+v", resumed, request)
	}
	if second.manager.config.Sessions.Count() != 1 {
		t.Fatalf("sessions=%d", second.manager.config.Sessions.Count())
	}

	// An explicit stop ends the lease and forgets the record, so the next start does not resume it.
	session := second.manager.config.Sessions
	session.mu.RLock()
	var key SessionKey
	for k := range session.sessions {
		key = k
	}
	session.mu.RUnlock()
	if err := session.Revoke(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "record removal", func() bool { records, _ := store.Load(); return len(records) == 0 })
	if second.stoppedLeases() != 1 {
		t.Fatalf("stop calls=%d", second.stoppedLeases())
	}
}

// a test VM feat5: pb update restarted the host runtime and both foreground
// units (pb preview, pb tunnel) died 30 s later: nothing in the new runtime
// renewed their leases, so the server marked them owner_lost. A foreground
// temporary tunnel now keeps its lease across the restart and resumes as soon as its
// CLI reattaches with the same owner session, never before.
func TestForegroundLeaseResumesWhenItsCLIReattachesAfterAHostRuntimeRestart(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, false)
	<-first.resolver.started
	first.stop()
	if first.stoppedLeases() != 0 {
		t.Fatalf("runtime restart stopped the foreground lease %d times", first.stoppedLeases())
	}
	records, err := store.Load()
	if err != nil || len(records) != 1 || !records[0].Foreground {
		t.Fatalf("foreground temporary tunnel not recorded for resume: %+v err=%v", records, err)
	}

	second := startRuntimeRun(t, store, "boot_1", now, serverLease(request, 4, "ready"))
	restored := make(chan struct{})
	go func() { second.manager.RestoreBackground(context.Background()); close(restored) }()
	select {
	case <-second.resolver.started:
		t.Fatal("foreground temporary tunnel resumed before its CLI reattached")
	case <-time.After(400 * time.Millisecond):
	}
	// The CLI's reattach acquires the same owner session on the new runtime.
	if _, err := second.owners.Acquire(OwnerSessionLeaseRequest{OwnerSessionID: request.OwnerSessionID, Target: leaseTarget(request.Target)}, "local_reacquire"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.resolver.started:
	case <-time.After(3 * time.Second):
		t.Fatal("foreground temporary tunnel did not resume after its CLI reattached")
	}
	<-restored
	second.resolver.mu.Lock()
	resumed := second.resolver.requests[0]
	second.resolver.mu.Unlock()
	if resumed.TunnelID != request.TunnelID || resumed.Endpoint != request.Endpoint || resumed.ExpectedGeneration != 4 {
		t.Fatalf("resumed %+v from %+v", resumed, request)
	}
}

func TestATunnelThatCannotResumeYetDoesNotHoldUpTheOthers(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "tunnel", "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, true)
	<-first.resolver.started
	first.stop()
	// Sorted before the background tunnel; its CLI never comes back, so it keeps waiting.
	waiting := BackgroundRecord{OSBootID: "boot_1", Request: request, Foreground: true}
	waiting.Request.OperationID, waiting.Request.OwnerSessionID = "a_"+request.OperationID, "session_00000000-0000-4000-8000-000000000001"
	if err := store.Save(waiting); err != nil {
		t.Fatal(err)
	}
	second := startRuntimeRun(t, store, "boot_1", now, serverLease(request, 4, "ready"))
	ctx, cancel := context.WithCancel(context.Background())
	restored := make(chan struct{})
	go func() { defer close(restored); second.manager.RestoreBackground(ctx) }()
	select {
	case <-second.resolver.started:
	case <-time.After(2 * time.Second):
		t.Error("the background tunnel waits for the one whose CLI is gone")
	}
	cancel()
	<-restored
}

func TestBackgroundLeaseIsNotResumedAfterAReboot(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, true)
	<-first.resolver.started
	first.stop()

	second := startRuntimeRun(t, store, "boot_2", now, serverLease(request, 4, "ready"))
	second.manager.RestoreBackground(context.Background())
	if second.manager.config.Sessions.Count() != 0 {
		t.Fatal("a temporary tunnel from the previous boot was resumed")
	}
	if records, _ := store.Load(); len(records) != 0 {
		t.Fatalf("stale record kept: %+v", records)
	}
}

// Made permanent while it ran: it has no time limit left and serves until the edges serve its tunnel.
func TestBackgroundLeaseMadePermanentResumesAfterARestart(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, true)
	<-first.resolver.started
	first.stop()

	second := startRuntimeRun(t, store, "boot_1", now, func(ctx context.Context, stored Lease) (Lease, error) {
		lease, err := serverLease(request, 4, "ready")(ctx, stored)
		lease.UserDeadline, lease.Permanent = nil, true
		return lease, err
	})
	second.manager.RestoreBackground(context.Background())
	if second.manager.config.Sessions.Count() != 1 {
		t.Fatalf("sessions=%d", second.manager.config.Sessions.Count())
	}
}

func TestBackgroundLeaseThatEndedOnTheServerIsDroppedOnRestore(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	store := NewBackgroundStore(filepath.Join(t.TempDir(), "background.json"))
	first := startRuntimeRun(t, store, "boot_1", now, nil)
	request := first.dispatchLocal(t, now, true)
	<-first.resolver.started
	first.stop()

	gone := func(_ context.Context, stored Lease) (Lease, error) {
		return Lease{}, errors.Join(ErrDispatchInvalid, errors.New("temporary tunnel not found"))
	}
	second := startRuntimeRun(t, store, "boot_1", now, gone)
	var dropped []string
	second.manager.config.Background.Dropped = func(id string) { dropped = append(dropped, id) }
	second.manager.RestoreBackground(context.Background())
	// Its other stored state (the capture setting) must go with it: deleted just before a restart, it never ran to end it.
	if len(dropped) != 1 || dropped[0] != request.TunnelID {
		t.Fatalf("dropped = %v, want %s", dropped, request.TunnelID)
	}
	if second.manager.config.Sessions.Count() != 0 {
		t.Fatal("an ended temporary tunnel was resumed")
	}
	if records, _ := store.Load(); len(records) != 0 {
		t.Fatalf("ended temporary tunnel kept: %+v", records)
	}
}

func TestBackgroundStoreRoundTripsAndIgnoresAnUnreadableFile(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state", "background.json")
	store := NewBackgroundStore(path)
	if records, err := store.Load(); err != nil || len(records) != 0 {
		t.Fatalf("missing file: %+v %v", records, err)
	}
	request := testDispatchRequest(t, now)
	if err := store.Save(BackgroundRecord{OSBootID: "boot_1", Request: request}); err != nil {
		t.Fatal(err)
	}
	if records, err := store.Load(); err != nil || len(records) != 1 || records[0].Request.RequestHash != request.RequestHash {
		t.Fatalf("round trip: %+v %v", records, err)
	}
	if err := store.Remove(request.OperationID); err != nil {
		t.Fatal(err)
	}
	if records, err := store.Load(); err != nil || len(records) != 0 {
		t.Fatalf("after remove: %+v %v", records, err)
	}
}

func TestDroppingAStaleRecordKeepsTheStateOfAServedLease(t *testing.T) {
	now := time.Date(2098, 1, 2, 3, 4, 5, 0, time.UTC)
	run := startRuntimeRun(t, NewBackgroundStore(filepath.Join(t.TempDir(), "background.json")), "boot_1", now, nil)
	request := run.dispatchLocal(t, now, true)
	<-run.resolver.started
	var dropped []string
	run.manager.config.Background.Dropped = func(id string) { dropped = append(dropped, id) }
	run.manager.dropBackground(BackgroundRecord{OSBootID: "boot_1", Request: request})
	if len(dropped) != 0 {
		t.Fatalf("the served temporary tunnel's state was dropped: %v", dropped)
	}
}
