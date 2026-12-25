//go:build darwin || linux

package session

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

// A closed terminal's name is free: for a new terminal, after a restart of the owner, and until the closed one is
// started again.
func TestAClosedTerminalsNameIsFree(t *testing.T) {
	workspace, root := t.TempDir(), t.TempDir()
	adapter, err := pty.NewAdapter(workspace)
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*Manager, *store.Store) {
		state, err := store.Open(t.Context(), store.Config{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = state.Close() })
		manager, err := NewManager(ManagerConfig{Store: state, Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }, HistoryBytes: 1 << 20, AttachmentBytes: 1 << 20, TerminationTimeout: 3 * time.Second, TerminationGrace: 100 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		shutdownAtEnd(t, manager)
		return manager, state
	}
	request := func(id string) CreateRequest {
		return CreateRequest{ID: id, Name: "build", Command: shellCommand("/bin/sh", workspace, "exec sleep 60")}
	}
	manager, state := open()
	for _, id := range []string{"first", "second"} {
		if _, err := manager.Create(t.Context(), request(id)); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		if _, err := manager.Create(t.Context(), request("third")); !errors.Is(err, ErrSessionExists) {
			t.Fatalf("a running terminal's name was given again: %v", err)
		}
		if id == "second" {
			if _, err := manager.RestartContext(t.Context(), "first"); !errors.Is(err, ErrSessionExists) {
				t.Fatalf("restart under the name of a running terminal: %v", err)
			}
		}
		if _, err := manager.Close(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	manager, _ = open()
	if got := len(manager.List()); got != 2 {
		t.Fatalf("%d terminals after a restart, want both closed ones", got)
	}
	if _, err := manager.RestartContext(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete("second"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(t.Context(), request("third")); !errors.Is(err, ErrSessionExists) {
		t.Fatalf("deleting a closed terminal freed the name of a running one: %v", err)
	}
}

// A shell that ended by itself is over like a closed terminal: neither the limit nor its name refuse the next one.
func TestAnExitedTerminalCountsTowardsNothing(t *testing.T) {
	workspace := t.TempDir()
	adapter, err := pty.NewAdapter(workspace)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerConfig{MaxSessions: 1, Launch: func(command pty.Command) (PTYProcess, error) { return adapter.Start(command) }, HistoryBytes: 1 << 20, AttachmentBytes: 1 << 20, TerminationTimeout: 3 * time.Second, TerminationGrace: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	shutdownAtEnd(t, manager)
	first, err := manager.Create(t.Context(), CreateRequest{Name: "build", Command: shellCommand("/bin/sh", workspace, "exit 0")})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, manager, first.ID, Exited)
	request := CreateRequest{Name: "build", Command: shellCommand("/bin/sh", workspace, "exec sleep 60")}
	if _, err := manager.Create(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	request.Name = "other"
	if _, err := manager.Create(t.Context(), request); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("a second running terminal where one may run: %v", err)
	}
}
