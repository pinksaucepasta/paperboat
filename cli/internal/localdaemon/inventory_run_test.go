package localdaemon

import (
	"context"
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
	inventory.reconcileMachines = func(ctx context.Context, _ []api.UserMachine) error {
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
