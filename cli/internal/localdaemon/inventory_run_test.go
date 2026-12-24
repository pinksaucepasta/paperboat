package localdaemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// A sign-in starts the service, managed SSH reports ready, the change stream gives its first answer and pb login asks
// for a refresh, all while the first pass runs: each made its own pass over everything (six machine lists, 2026-12-23).
func TestAsksDuringAPassShareTheNextOne(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	var passes atomic.Int32
	asked := make(chan error, 3)
	var inventory *Inventory
	inventory, err = NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second,
		Events: hub.Subscribe(machineevents.TopicInventory), AccessEvents: hub.Subscribe(machineevents.TopicMachineAccess),
		OnRefresh: func(error) { passes.Add(1) },
		OnMachines: func(context.Context, []api.UserMachine) {
			if passes.Load() > 0 {
				return
			}
			inventory.RequestRefresh()
			hub.Push(nil, true)
			for range cap(asked) {
				go func() { asked <- inventory.Refresh(t.Context()) }()
			}
			time.Sleep(200 * time.Millisecond)
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	for range cap(asked) {
		if err := <-asked; err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(defaultEventRefreshSpacing + 500*time.Millisecond) // past every debounce
	cancel()
	<-done
	if got := passes.Load(); got != 2 {
		t.Fatalf("%d passes for the start and five asks during it, want 2", got)
	}
}

// A change announced after a refresh began is not covered by it.
func TestAChangeDuringAnAskedRefreshIsReadAgain(t *testing.T) {
	source := &gatedMachineSource{began: make(chan struct{}, 8), release: make(chan struct{}, 8)}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: 30 * time.Second,
		Events: hub.Subscribe(machineevents.TopicInventory), EventRefreshSpacing: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-source.began
	source.release <- struct{}{}
	asked := make(chan error, 1)
	go func() { asked <- inventory.Refresh(t.Context()) }()
	<-source.began
	hub.Push([]machineevents.Topic{machineevents.TopicInventory}, true)
	time.Sleep(200 * time.Millisecond) // the debounce ends while the asked pass still runs
	source.release <- struct{}{}
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	select {
	case <-source.began:
		source.release <- struct{}{}
	case <-time.After(5 * time.Second):
		t.Fatal("a change announced during a refresh was not read")
	}
}

type gatedMachineSource struct{ began, release chan struct{} }

func (s *gatedMachineSource) ListUserMachines(ctx context.Context) ([]api.UserMachine, error) {
	s.began <- struct{}{}
	select {
	case <-s.release:
		return []api.UserMachine{{ID: "machine_1", Alias: "studio"}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// One caller leaving does not end the refresh for the others; the last one leaving does.
func TestARefreshEndsOnlyWhenEveryoneWhoAskedHasLeft(t *testing.T) {
	source := &gatedMachineSource{began: make(chan struct{}, 8), release: make(chan struct{}, 8)}
	inventory, _ := newTestInventory(t, source, time.Now)
	inventory.requestTimeout = 30 * time.Second
	ask := func() (context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { result <- inventory.Refresh(ctx) }()
		return cancel, result
	}
	inventory.mu.Lock() // a pass is running
	leave, left := ask()
	time.Sleep(50 * time.Millisecond)
	stay, stayed := ask()
	time.Sleep(50 * time.Millisecond)
	inventory.mu.Unlock()
	<-source.began
	leave()
	if err := <-left; err != context.Canceled {
		t.Fatalf("the caller that left got %v", err)
	}
	source.release <- struct{}{}
	if err := <-stayed; err != nil {
		t.Fatalf("the caller that stayed got %v", err)
	}
	stay()

	leave, left = ask()
	<-source.began
	leave()
	<-left
	inventory.mu.Lock() // free only once the abandoned pass has ended, well before its 30 s budget
	defer inventory.mu.Unlock()
}

type completionBesideReconcile struct {
	MachineSource
	reading, reconciling chan struct{}
}

func (s completionBesideReconcile) ListCompletionItems(ctx context.Context, _ []api.UserMachine) ([]localapi.CompletionItem, error) {
	close(s.reading)
	select {
	case <-s.reconciling:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The local reconcile and the completions both need only the machine list: neither waits for the other.
func TestCompletionsAreReadBesideTheReconcile(t *testing.T) {
	source := completionBesideReconcile{&scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}, make(chan struct{}), make(chan struct{})}
	inventory, _ := newTestInventory(t, source, time.Now)
	var once sync.Once
	inventory.reconcileMachines = func(ctx context.Context, _ []api.UserMachine, _ Reads) error {
		once.Do(func() { close(source.reconciling) })
		select {
		case <-source.reading:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := inventory.Refresh(t.Context()); err != nil {
		t.Fatalf("one waited for the other: %v", err)
	}
}

// Each change topic asks for what it can have changed and nothing else.
func TestEachWakeReadsOnlyWhatItCanHaveChanged(t *testing.T) {
	source := &countingInventorySource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	hub.Push(nil, true)
	nudge := make(chan struct{}, 1)
	reads := make(chan Reads, 8)
	refreshed := make(chan struct{}, 8)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, EventRefreshSpacing: time.Millisecond, Nudge: nudge,
		Events: hub.Subscribe(machineevents.TopicInventory), AccessEvents: hub.Subscribe(machineevents.TopicMachineAccess), PresenceEvents: hub.Subscribe(machineevents.TopicPresence), InboxEvents: hub.Subscribe(machineevents.TopicTeamInbox),
		ReconcileMachines: func(_ context.Context, _ []api.UserMachine, want Reads) error { reads <- want; return nil },
		OnRefresh:         func(error) { refreshed <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-refreshed
	if got := <-reads; got != ReadAll {
		t.Fatalf("the start reads %b, want everything", got)
	}
	push := func(topics ...machineevents.Topic) func() { return func() { hub.Push(topics, true) } }
	for _, step := range []struct {
		name  string
		wake  func()
		lists int32
		reads Reads // 0: no machine is looked at
	}{
		{"inventory", push(machineevents.TopicInventory), 1, ReadMachines},
		{"machine_access", push(machineevents.TopicMachineAccess), 1, ReadMachines | ReadWorkspaces | ReadServices},
		{"team_inbox", push(machineevents.TopicTeamInbox), 0, 0},
		{"managed SSH ready", inventory.LocalChange, 0, applyLocal},
		{"local access step", func() { nudge <- struct{}{} }, 0, applyLocal},
		{"network change", inventory.RequestRefresh, 1, ReadAll},
	} {
		before := source.lists.Load()
		step.wake()
		select {
		case <-refreshed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no pass", step.name)
		}
		var got Reads
		select {
		case got = <-reads:
		default:
		}
		if lists := source.lists.Load() - before; lists != step.lists || got != step.reads {
			t.Fatalf("%s: %d machine lists, reads %b; want %d and %b", step.name, lists, got, step.lists, step.reads)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Machines came or went right after a list: the next one waits its turn.
	before := source.lists.Load()
	push(machineevents.TopicPresence)()
	time.Sleep(50 * time.Millisecond)
	if lists := source.lists.Load() - before; lists != 0 {
		t.Fatalf("presence right after a list: %d machine lists, want none for %v", lists, presenceSpacing)
	}
	if got := source.completions.Load(); got != 1 {
		t.Fatalf("temporary tunnels and terminals were read %d times, want the start's", got)
	}
}

// Names follow the machine list without a read, and a removed machine's temporary tunnels and terminals go with it.
func TestCompletionsFollowTheMachineListWithoutAReading(t *testing.T) {
	source := AuthenticatedMachineSource{}
	inventory := &Inventory{source: source, completion: localapi.CompletionSnapshot{Schema: localapi.CompletionSchemaV1, ObservedAt: time.Now(), Items: []localapi.CompletionItem{
		{Kind: "machine", Value: "old", Description: "old", EnvironmentID: "environment_1"},
		{Kind: "session", Value: "session_kept", Description: "kept", EnvironmentID: "environment_1"},
		{Kind: "session", Value: "session_gone", Description: "gone", EnvironmentID: "environment_2"},
	}}}
	inventory.renameCompletions([]api.UserMachine{{ID: "machine_1", Alias: "new", EnvironmentID: "environment_1"}})
	var values []string
	for _, item := range inventory.completion.Items {
		values = append(values, item.Value)
	}
	if want := []string{"machine_1", "new", "session_kept"}; !slices.Equal(values, want) {
		t.Fatalf("completions %q, want %q", values, want)
	}
}

func TestPeersAreWarmedUntilReady(t *testing.T) {
	var failure error
	var calls int
	warm := peerWarmer(func(context.Context, []api.UserMachine) error { calls++; return failure }, time.Second, func(error) {})
	online := []api.UserMachine{{ID: "machine_1", Online: true, InstallationGeneration: 1}}
	if warm(t.Context(), nil) || !warm(t.Context(), online) {
		t.Fatal("warmed without a reachable machine, or not with one")
	}
	failure = errors.New("refused")
	if warm(t.Context(), online) {
		t.Fatal("a failed warm-up counted")
	}
	failure = nil // the tunnel reports none while it waits out a failure
	if warm(t.Context(), online) || calls != 4 {
		t.Fatal("a warm-up right after a failure counted")
	}
}

// A Team Inbox read that failed (its request fell into a server restart) is repeated on the timer while the change
// stream is healthy: no event announces the same request again.
func TestAFailedInboxReadIsRepeated(t *testing.T) {
	source := &accountMachineSource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}}
	source.set(nil, errors.New("control plane is restarting"))
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	var passes atomic.Int32
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second,
		Events: hub.Subscribe(machineevents.TopicInventory), EventRefreshSpacing: time.Hour, OnRefresh: func(error) { passes.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	hub.Push(nil, true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	waitFor("the failed read was not repeated", func() bool { return passes.Load() >= 3 })
	source.set(&localapi.AccountStatus{Email: "dev@example.test"}, nil)
	waitFor("the account never came", func() bool {
		snapshot, err := store.Snapshot(t.Context())
		return err == nil && snapshot.Account != nil
	})
	time.Sleep(200 * time.Millisecond)
	settled := passes.Load()
	time.Sleep(6 * time.Second) // past the backoff of the failed reads
	if got := passes.Load(); got != settled {
		t.Fatalf("%d more passes after the read succeeded", got-settled)
	}
}
