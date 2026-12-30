//go:build linux

package sessionowner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

func TestRouterKeepsOldSessionsWithTheirOwnerAndAdmitsNewSessionsGlobally(t *testing.T) {
	oldManager, oldWorkspace, shell := newRouterTestManager(t)
	newManager, newWorkspace, _ := newRouterTestManager(t)
	oldGeneration, newGeneration := generation(1), generation(2)
	oldOwner := authenticatedRouterOwner(t, oldGeneration, oldManager, oldWorkspace, shell)
	newOwner := authenticatedRouterOwner(t, newGeneration, newManager, newWorkspace, shell)
	available := map[string]Owner{oldGeneration: oldOwner, newGeneration: newOwner}
	metadata := map[string]Owner{
		oldGeneration: {Descriptor: oldOwner.Descriptor},
	}
	router, err := NewRouter(oldGeneration, metadata, 2, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}

	oldSession, err := remote.Create(context.Background(), session.CreateRequest{
		Name:    "old-session",
		Command: routerShellCommand(shell, oldWorkspace, `printf 'old-ready'; IFS= read -r input; printf 'old:%s' "$input"; exec sleep 60`),
	})
	if err != nil {
		t.Fatalf("create old session: %v", err)
	}

	metadata[newGeneration] = Owner{Descriptor: newOwner.Descriptor}
	if err := router.SetOwners(newGeneration, metadata); err != nil {
		t.Fatalf("switch active generation: %v", err)
	}

	if snapshot, err := remote.Snapshot(oldSession.ID); err != nil || snapshot.ID != oldSession.ID || snapshot.Name != "old-session" {
		t.Fatalf("old session snapshot routed to its owner: snapshot=%#v err=%v", snapshot, err)
	}
	attached, err := remote.AttachLive(oldSession.ID, "att_router")
	if err != nil {
		t.Fatalf("attach to old owner: %v", err)
	}
	input := session.InputKey{ClientID: "client", AttachmentID: "att_router", Generation: oldSession.Generation, InputID: "input-router"}
	if decision, err := remote.Write(oldSession.ID, input, []byte("from-router\n")); err != nil || decision.Status != session.InputAccepted {
		t.Fatalf("write to old owner: decision=%#v err=%v", decision, err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var output []byte
	var waitFrom uint64 // the end of what this reader holds
	for !bytes.Contains(output, []byte("old:from-router")) {
		event, err := remote.WaitNext(waitCtx, oldSession.ID, "att_router", waitFrom)
		if err == nil {
			waitFrom = event.EndSequence
		}
		if err != nil {
			t.Fatalf("read old owner output (attached at %d): %q: %v", attached.Replay.ToSequence, output, err)
		}
		output = append(output, event.Data...)
	}

	newSession, err := remote.Create(context.Background(), session.CreateRequest{
		Name:    "new-session",
		Command: routerShellCommand(shell, newWorkspace, `printf 'new-ready'; exec sleep 60`),
	})
	if err != nil {
		t.Fatalf("create in active owner: %v", err)
	}
	if newManager.List()[0].ID != newSession.ID || oldManager.List()[0].ID != oldSession.ID {
		t.Fatal("create or route changed the generation that owns a session")
	}
	// Attachments are bounded per session by the session manager, not across the machine, so a
	// second session takes its own attachment while another session already has one.
	if _, err := remote.AttachLive(newSession.ID, "att_second_session"); err != nil {
		t.Fatalf("attachment to a second session: %v", err)
	}

	listed := remote.List()
	if err := remote.LastError(); err != nil || len(listed) != 2 {
		t.Fatalf("aggregate owner list: sessions=%#v err=%v", listed, err)
	}
	listedIDs := map[string]string{}
	for _, snapshot := range listed {
		listedIDs[snapshot.ID] = snapshot.Name
	}
	if listedIDs[oldSession.ID] != "old-session" || listedIDs[newSession.ID] != "new-session" {
		t.Fatalf("aggregate list lost generation ownership: %#v", listedIDs)
	}
	counts := remote.ResourceCounts()
	if err := remote.LastError(); err != nil || counts["sessions"] != 2 || counts["processes"] != 2 || counts["attachments"] != 2 {
		t.Fatalf("aggregate resources: counts=%v err=%v", counts, err)
	}

	if _, err := remote.Create(context.Background(), session.CreateRequest{
		Name:    "old-session",
		Command: routerShellCommand(shell, newWorkspace, "exec sleep 60"),
	}); !errors.Is(err, session.ErrSessionExists) {
		t.Fatalf("cross-owner name collision: got %v", err)
	}
	if _, err := remote.Create(context.Background(), session.CreateRequest{
		Name:    "third-session",
		Command: routerShellCommand(shell, newWorkspace, "exec sleep 60"),
	}); !errors.Is(err, session.ErrResourceLimit) {
		t.Fatalf("global retained-session limit: got %v", err)
	}
	// A previous owner that cannot start leaves only its own sessions
	// unavailable; the active generation keeps serving terminals.
	delete(available, oldGeneration)
	if listed := remote.List(); remote.LastError() != nil || len(listed) != 1 || listed[0].ID != newSession.ID {
		t.Fatalf("unavailable old owner must not hide active sessions: sessions=%#v err=%v", listed, remote.LastError())
	}
	if _, err := remote.Snapshot(oldSession.ID); err == nil {
		t.Fatal("session of an unavailable owner was served")
	}
}

func TestRouterReopensArchivedSessionOnCurrentOwnerCodeWithoutCatalogMutation(t *testing.T) {
	oldManager, oldWorkspace, shell := newRouterTestManager(t)
	activeManager, activeWorkspace, _ := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(41), generation(42)
	staleDescriptor := testOwnerDescriptor(t, oldGeneration, oldWorkspace, shell)
	activeDescriptor := testOwnerDescriptor(t, activeGeneration, activeWorkspace, shell)
	activeDescriptor.Source.Version = "current"
	activeDescriptor.Source.SHA256 = strings.Repeat("b", 64)
	activeDescriptor.Source.Length = 2
	activeDescriptor.Executable = filepath.Join(t.TempDir(), "paperboat-current")
	if err := activeDescriptor.Validate(); err != nil {
		t.Fatalf("current active descriptor: %v", err)
	}

	oldSession, err := oldManager.Create(context.Background(), session.CreateRequest{
		Name:    "archived-shell",
		Command: routerShellCommand(shell, oldWorkspace, `printf 'ready'; IFS= read -r input; printf 'after-update:%s' "$input"; exec sleep 60`),
	})
	if err != nil {
		t.Fatalf("create archived session: %v", err)
	}

	// The protected catalog still held the old source when Connections built
	// its router. Reconcile then rewrites this stopped generation to the active
	// verified source; Ensure returns that freshly authenticated descriptor.
	reopenedDescriptor := staleDescriptor
	reopenedDescriptor.Source = activeDescriptor.Source
	reopenedDescriptor.Executable = activeDescriptor.Executable
	if err := reopenedDescriptor.Validate(); err != nil {
		t.Fatalf("reopened descriptor: %v", err)
	}
	reopenedOwner := authenticatedRouterOwner(t, oldGeneration, oldManager, oldWorkspace, shell)
	reopenedOwner.Descriptor = reopenedDescriptor
	reopenedOwner.Identity.ExecutableSHA256 = activeDescriptor.Source.SHA256
	activeOwner := authenticatedRouterOwner(t, activeGeneration, activeManager, activeWorkspace, shell)
	activeOwner.Descriptor = activeDescriptor
	activeOwner.Identity.ExecutableSHA256 = activeDescriptor.Source.SHA256
	metadata := map[string]Owner{
		oldGeneration:    {Descriptor: staleDescriptor},
		activeGeneration: {Descriptor: activeDescriptor},
	}
	available := map[string]Owner{oldGeneration: reopenedOwner, activeGeneration: activeOwner}
	router, err := NewRouter(activeGeneration, metadata, 4, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := remote.Snapshot(oldSession.ID)
	if err != nil || snapshot.ID != oldSession.ID || snapshot.Name != "archived-shell" {
		t.Fatalf("old session reopened through current authenticated code: snapshot=%#v err=%v", snapshot, err)
	}
	if err := remote.LastError(); err != nil {
		t.Fatalf("router rejected the source transition before reaching its owner: %v", err)
	}
	if _, err := remote.AttachLive(oldSession.ID, "att_reopened"); err != nil {
		t.Fatalf("attach through reopened owner: %v", err)
	}
	key := session.InputKey{ClientID: "client-reopened", AttachmentID: "att_reopened", Generation: oldSession.Generation, InputID: "input-after-update"}
	if decision, err := remote.Write(oldSession.ID, key, []byte("kept\n")); err != nil || decision.Status != session.InputAccepted {
		t.Fatalf("write after owner reopen: decision=%#v err=%v", decision, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var output []byte
	var waitFrom uint64 // the end of what this reader holds
	for !bytes.Contains(output, []byte("after-update:kept")) {
		event, err := remote.WaitNext(ctx, oldSession.ID, "att_reopened", waitFrom)
		if err == nil {
			waitFrom = event.EndSequence
		}
		if err != nil {
			t.Fatalf("read input response after owner reopen: %q: %v", output, err)
		}
		output = append(output, event.Data...)
	}
	if len(activeManager.List()) != 0 || len(oldManager.List()) != 1 {
		t.Fatal("archived session moved away from its original generation store")
	}
}

func TestRouterRejectsArchivedCodeTransitionOutsideCurrentActiveSource(t *testing.T) {
	oldManager, oldWorkspace, shell := newRouterTestManager(t)
	activeManager, activeWorkspace, _ := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(43), generation(44)
	oldDescriptor := testOwnerDescriptor(t, oldGeneration, oldWorkspace, shell)
	activeDescriptor := testOwnerDescriptor(t, activeGeneration, activeWorkspace, shell)
	activeDescriptor.Source.Version = "current"
	activeDescriptor.Source.SHA256 = strings.Repeat("b", 64)
	activeDescriptor.Source.Length = 2
	activeDescriptor.Executable = filepath.Join(t.TempDir(), "paperboat-current")

	metadata := map[string]Owner{
		oldGeneration:    {Descriptor: oldDescriptor},
		activeGeneration: {Descriptor: activeDescriptor},
	}
	activeOwner := authenticatedRouterOwner(t, activeGeneration, activeManager, activeWorkspace, shell)
	activeOwner.Descriptor = activeDescriptor
	activeOwner.Identity.ExecutableSHA256 = activeDescriptor.Source.SHA256

	for name, alter := range map[string]func(*Descriptor){
		"unrecognized source": func(descriptor *Descriptor) {
			descriptor.Source = activeDescriptor.Source
			descriptor.Source.SHA256 = strings.Repeat("c", 64)
			descriptor.Source.Length = 3
			descriptor.Executable = activeDescriptor.Executable
		},
		"changed immutable workspace": func(descriptor *Descriptor) {
			descriptor.Source = activeDescriptor.Source
			descriptor.Executable = activeDescriptor.Executable
			descriptor.Workspace = filepath.Join(oldWorkspace, "other")
		},
	} {
		t.Run(name, func(t *testing.T) {
			descriptor := oldDescriptor
			alter(&descriptor)
			if err := descriptor.Validate(); err != nil {
				t.Fatalf("transition descriptor: %v", err)
			}
			owner := authenticatedRouterOwner(t, oldGeneration, oldManager, oldWorkspace, shell)
			owner.Descriptor = descriptor
			owner.Identity.ExecutableSHA256 = descriptor.Source.SHA256
			available := map[string]Owner{oldGeneration: owner, activeGeneration: activeOwner}
			router, err := NewRouter(activeGeneration, metadata, 4, ensureRouterOwner(available))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := router.Call(context.Background(), "List", []byte(`{}`)); !errors.Is(err, session.ErrOwnerUnavailable) {
				t.Fatalf("untrusted source transition was accepted: %v", err)
			}
		})
	}
}

func TestRouterBoundsCatalogAndFailsClosedOnOverLimitOwnerList(t *testing.T) {
	first, firstWorkspace, shell := newRouterTestManager(t)
	second, secondWorkspace, _ := newRouterTestManager(t)
	firstGeneration, secondGeneration, thirdGeneration := generation(11), generation(12), generation(13)
	firstOwner := authenticatedRouterOwner(t, firstGeneration, first, firstWorkspace, shell)
	secondOwner := authenticatedRouterOwner(t, secondGeneration, second, secondWorkspace, shell)
	available := map[string]Owner{firstGeneration: firstOwner, secondGeneration: secondOwner}
	metadata := map[string]Owner{
		firstGeneration:  {Descriptor: firstOwner.Descriptor},
		secondGeneration: {Descriptor: secondOwner.Descriptor},
	}
	router, err := NewRouter(firstGeneration, metadata, 1, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"List", "ResourceCounts"} {
		if _, err := router.Call(context.Background(), op, []byte(`{"unexpected":true}`)); !errors.Is(err, session.ErrInvalidSession) {
			t.Fatalf("malformed %s request must be rejected: %v", op, err)
		}
	}
	for index, name := range []string{"bound-one", "bound-two"} {
		if _, err := first.Create(context.Background(), session.CreateRequest{
			Name:    name,
			Command: routerShellCommand(shell, firstWorkspace, "exec sleep 60"),
		}); err != nil {
			t.Fatalf("seed owner session %d: %v", index, err)
		}
	}
	// Sessions an owner already holds past the ceiling stay listed and reachable; the ceiling only
	// refuses new sessions.
	if _, err := router.Call(context.Background(), "List", []byte(`{}`)); err != nil {
		t.Fatalf("list with sessions past the ceiling: %v", err)
	}
	if _, err := router.Call(context.Background(), "Create", []byte(`{"Request":{"Name":"past-ceiling"}}`)); !errors.Is(err, session.ErrResourceLimit) {
		t.Fatalf("create past the ceiling must be refused: got %v", err)
	}

	thirdOwner := Owner{Descriptor: testOwnerDescriptor(t, thirdGeneration, t.TempDir(), shell)}
	tooMany := map[string]Owner{
		firstGeneration:  metadata[firstGeneration],
		secondGeneration: metadata[secondGeneration],
		thirdGeneration:  thirdOwner,
	}
	if err := router.SetOwners(firstGeneration, tooMany); !errors.Is(err, session.ErrInvalidSession) {
		t.Fatalf("catalog owner bound: got %v", err)
	}
}

func TestRouterRejectsAMalformedOwnerListAndMismatchedOwnerIdentity(t *testing.T) {
	first, firstWorkspace, shell := newRouterTestManager(t)
	second, secondWorkspace, _ := newRouterTestManager(t)
	firstGeneration, secondGeneration := generation(21), generation(22)
	firstOwner := authenticatedRouterOwner(t, firstGeneration, first, firstWorkspace, shell)
	secondOwner := authenticatedRouterOwner(t, secondGeneration, second, secondWorkspace, shell)
	metadata := map[string]Owner{
		firstGeneration:  {Descriptor: firstOwner.Descriptor},
		secondGeneration: {Descriptor: secondOwner.Descriptor},
	}
	twice := secondOwner
	twice.Call = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(struct{ V0 []session.Snapshot }{[]session.Snapshot{{ID: "same", Name: "one"}, {ID: "same", Name: "two"}}})
	}
	available := map[string]Owner{firstGeneration: firstOwner, secondGeneration: twice}
	router, err := NewRouter(firstGeneration, metadata, 2, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := router.Call(context.Background(), "List", []byte(`{}`)); !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("one owner listing a session twice must fail closed: %v", err)
	}

	mismatchedIdentity := secondOwner
	mismatchedIdentity.Identity.Generation = firstGeneration
	available[secondGeneration] = mismatchedIdentity
	identityRouter, err := NewRouter(firstGeneration, metadata, 2, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := identityRouter.Call(context.Background(), "List", []byte(`{}`)); !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("mismatched authenticated generation must fail closed: %v", err)
	}

	retiredOwner := secondOwner
	retiredOwner.Identity.Retired = true
	available[secondGeneration] = retiredOwner
	retiredRouter, err := NewRouter(firstGeneration, metadata, 2, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retiredRouter.Call(context.Background(), "List", []byte(`{}`)); !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("retired owner must not receive session RPCs: %v", err)
	}

	otherAccount := secondOwner.Descriptor
	otherAccount.RuntimeRoot = filepath.Join(secondWorkspace, "other-runtime")
	if err := otherAccount.Validate(); err != nil {
		t.Fatalf("valid cross-account descriptor fixture: %v", err)
	}
	crossAccount := map[string]Owner{
		firstGeneration:  {Descriptor: firstOwner.Descriptor},
		secondGeneration: {Descriptor: otherAccount},
	}
	if _, err := NewRouter(firstGeneration, crossAccount, 2, ensureRouterOwner(available)); !errors.Is(err, session.ErrInvalidSession) {
		t.Fatalf("cross-account owner catalog must be rejected: %v", err)
	}
}

func TestRouterSerializesConcurrentCreateAtGlobalLimit(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(31)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	metadata := map[string]Owner{gen: {Descriptor: owner.Descriptor}}
	router, err := NewRouter(gen, metadata, 1, ensureRouterOwner(map[string]Owner{gen: owner}))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		snapshot session.Snapshot
		err      error
	}
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for _, name := range []string{"concurrent-one", "concurrent-two"} {
		name := name
		wait.Add(1)
		go func() {
			defer wait.Done()
			snapshot, err := remote.Create(context.Background(), session.CreateRequest{
				Name:    name,
				Command: routerShellCommand(shell, workspace, "exec sleep 60"),
			})
			results <- result{snapshot: snapshot, err: err}
		}()
	}
	wait.Wait()
	close(results)
	successes, limited := 0, 0
	for result := range results {
		switch {
		case result.err == nil && result.snapshot.ID != "":
			successes++
		case errors.Is(result.err, session.ErrResourceLimit):
			limited++
		default:
			t.Fatalf("concurrent create result=%#v", result)
		}
	}
	if successes != 1 || limited != 1 || len(manager.List()) != 1 {
		t.Fatalf("global capacity overbooked: successes=%d limited=%d sessions=%#v", successes, limited, manager.List())
	}
}

// Two owners that hold one session, or two sessions of one name, once refused every new terminal of the machine with
// "terminal owner unavailable" for as long as both stayed (TestE2EUpdateAccess). The copy with a process is the session.
func TestRouterOpensNewTerminalsBesideASessionTwoOwnersHold(t *testing.T) {
	const shared = "terminal_00000000-0000-4000-8000-000000000021"
	for name, test := range map[string]struct {
		old, active           session.CreateRequest
		closeOld, closeActive bool
		listed                int
		fromOld               bool
	}{
		"both run":              {old: session.CreateRequest{ID: shared, Name: "shared"}, active: session.CreateRequest{ID: shared, Name: "shared"}, listed: 1},
		"only the old one runs": {old: session.CreateRequest{ID: shared, Name: "shared"}, active: session.CreateRequest{ID: shared, Name: "shared"}, closeActive: true, listed: 1, fromOld: true},
		"only the new one runs": {old: session.CreateRequest{ID: shared, Name: "shared"}, active: session.CreateRequest{ID: shared, Name: "shared"}, closeOld: true, listed: 1},
		"one name":              {old: session.CreateRequest{ID: "one", Name: "shared"}, active: session.CreateRequest{ID: "two", Name: "shared"}, listed: 2},
	} {
		// The catalog is read in the order of the generations: neither order may matter.
		for _, generations := range [][2]string{{generation(23), generation(24)}, {generation(24), generation(23)}} {
			t.Run(name+" "+generations[0][30:], func(t *testing.T) {
				oldManager, oldWorkspace, shell := newRouterTestManager(t)
				activeManager, activeWorkspace, _ := newRouterTestManager(t)
				for _, seed := range []struct {
					manager   *session.Manager
					workspace string
					request   session.CreateRequest
					stop      bool
				}{{oldManager, oldWorkspace, test.old, test.closeOld}, {activeManager, activeWorkspace, test.active, test.closeActive}} {
					seed.request.Command = routerShellCommand(shell, seed.workspace, "exec sleep 60")
					if _, err := seed.manager.Create(context.Background(), seed.request); err != nil {
						t.Fatal(err)
					}
					if seed.stop {
						if _, err := seed.manager.Close(context.Background(), seed.request.ID); err != nil {
							t.Fatal(err)
						}
					}
				}
				available := map[string]Owner{
					generations[0]: authenticatedRouterOwner(t, generations[0], oldManager, oldWorkspace, shell),
					generations[1]: authenticatedRouterOwner(t, generations[1], activeManager, activeWorkspace, shell),
				}
				router, err := NewRouter(generations[1], map[string]Owner{generations[0]: {Descriptor: available[generations[0]].Descriptor}, generations[1]: {Descriptor: available[generations[1]].Descriptor}}, 8, ensureRouterOwner(available))
				if err != nil {
					t.Fatal(err)
				}
				remote, err := router.Service()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := remote.Create(context.Background(), session.CreateRequest{ID: "new", Name: "new", Command: routerShellCommand(shell, activeWorkspace, "exec sleep 60")}); err != nil {
					t.Fatalf("a new terminal was refused: %v", err)
				}
				if listed := remote.List(); len(listed) != test.listed+1 {
					t.Fatalf("listed %#v, %v", listed, remote.LastError())
				}
				if test.listed == 1 {
					want := generations[1]
					if test.fromOld {
						want = generations[0]
					}
					if got := router.sessions[shared].generation; got != want {
						t.Fatalf("the session is served by %s, want %s", got, want)
					}
				}
			})
		}
	}
}

// An owner that hangs still runs its shells. A create under one of their IDs once started a second, empty shell at the
// active owner, and the running one was no longer shown.
func TestRouterHungOwnerKeepsItsTerminal(t *testing.T) {
	t.Run("listed before", func(t *testing.T) { testRouterHungOwnerKeepsItsTerminal(t, true) })
	// A worker that has just started never had a list from the owner: its store says what it runs.
	t.Run("never listed", func(t *testing.T) { testRouterHungOwnerKeepsItsTerminal(t, false) })
}

func testRouterHungOwnerKeepsItsTerminal(t *testing.T, listed bool) {
	oldManager, oldWorkspace, shell := newRouterTestManager(t)
	activeManager, activeWorkspace, _ := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(25), generation(26)
	active := authenticatedRouterOwner(t, activeGeneration, activeManager, activeWorkspace, shell)
	old := authenticatedRouterOwner(t, oldGeneration, oldManager, oldWorkspace, shell)
	var hangs atomic.Bool
	call := old.Call
	old.Call = func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		if hangs.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return call(ctx, op, body)
	}
	owners := map[string]Owner{oldGeneration: old, activeGeneration: active}
	router, err := NewRouter(activeGeneration, owners, 8, ensureRouterOwner(owners))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	request := session.CreateRequest{ID: "running", Name: "running", Command: routerShellCommand(shell, oldWorkspace, "exec sleep 60")}
	if _, err := oldManager.Create(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if listed {
		if got := remote.List(); len(got) != 1 {
			t.Fatalf("listed %#v, %v", got, remote.LastError())
		}
	} else {
		router.archive = func(_ context.Context, gen string, held bool) (workloadbridge.ArchiveMetadata, error) {
			metadata := workloadbridge.ArchiveMetadata{Generation: gen}
			if held {
				metadata.HeldIDs = []string{"running"}
			}
			return metadata, nil
		}
	}
	hangs.Store(true)
	request.Command = routerShellCommand(shell, activeWorkspace, "exec sleep 60")
	// The second attempt meets the pause after a failed answer instead of the hang itself.
	for range 2 {
		if _, err := remote.Create(t.Context(), request); !errors.Is(err, session.ErrOwnerUnavailable) {
			t.Fatalf("create under the ID of a running terminal: %v", err)
		}
	}
	if got := activeManager.List(); len(got) != 0 {
		t.Fatalf("a second shell was started: %#v", got)
	}
	fresh := request
	fresh.ID, fresh.Name = "fresh", "fresh"
	if _, err := remote.Create(t.Context(), fresh); err != nil {
		t.Fatalf("a new terminal was refused: %v", err)
	}
	hangs.Store(false)
	router.mu.Lock()
	router.unavailable[oldGeneration] = time.Now().Add(-time.Second)
	router.mu.Unlock()
	if _, err := remote.AttachLive(request.ID, "attachment"); err != nil {
		t.Fatalf("the running terminal did not come back: %v", err)
	}
}

// Opening an ended terminal right after an update finds it at the owner before: the new owner starts no shell for its ID,
// and a restart goes to the old one.
func TestRouterStartsNoSecondShellForAnEndedTerminal(t *testing.T) {
	oldManager, oldWorkspace, shell := newRouterTestManager(t)
	activeManager, activeWorkspace, _ := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(29), generation(30)
	active := authenticatedRouterOwner(t, activeGeneration, activeManager, activeWorkspace, shell)
	call := active.Call
	active.Call = func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		if op == "Create" {
			t.Error("the active owner was asked to start a shell")
		}
		return call(ctx, op, body)
	}
	owners := map[string]Owner{oldGeneration: authenticatedRouterOwner(t, oldGeneration, oldManager, oldWorkspace, shell), activeGeneration: active}
	request := session.CreateRequest{ID: "ended", Name: "ended", Command: routerShellCommand(shell, oldWorkspace, "exec sleep 60")}
	if _, err := oldManager.Create(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := oldManager.Close(t.Context(), request.ID); err != nil {
		t.Fatal(err)
	}
	router, err := NewRouter(activeGeneration, owners, 8, ensureRouterOwner(owners))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Create(t.Context(), request); !errors.Is(err, session.ErrSessionExists) {
		t.Fatalf("create under the ID of an ended terminal: %v", err)
	}
	if restarted, err := remote.RestartContext(t.Context(), request.ID); err != nil || restarted.State != session.Running {
		t.Fatalf("restart: %s, %v", restarted.State, err)
	}
	if got := oldManager.List(); len(got) != 1 || got[0].State != session.Running {
		t.Fatalf("the old owner holds %#v", got)
	}
}

// Closed terminals count towards nothing: neither their number nor their names refuse a new terminal or the list.
func TestRouterClosedTerminalsRefuseNothing(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(27), generation(28)
	old := authenticatedRouterOwner(t, oldGeneration, manager, workspace, shell)
	active := authenticatedRouterOwner(t, activeGeneration, manager, workspace, shell)
	closed := make([]session.Snapshot, 3*session.MaxListedRecords)
	for i := range closed {
		closed[i] = session.Snapshot{ID: fmt.Sprintf("closed-%d", i), Name: "build", State: session.Closed, Generation: 1, Exit: &pty.ExitResult{ExitedAt: time.Unix(int64(i+1), 0)}}
	}
	old.Call = func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(struct{ V0 []session.Snapshot }{closed})
	}
	owners := map[string]Owner{oldGeneration: old, activeGeneration: active}
	router, err := NewRouter(activeGeneration, owners, 8, ensureRouterOwner(owners))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	created, err := remote.Create(t.Context(), session.CreateRequest{Name: "build", Command: routerShellCommand(shell, workspace, "exec sleep 60")})
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, snapshot := range remote.List() {
		listed[snapshot.ID] = true
	}
	if len(listed) != session.MaxListedRecords || !listed[created.ID] || !listed[closed[len(closed)-1].ID] || listed[closed[0].ID] {
		t.Fatalf("%d terminals listed, %v; want the running one and the newest closed", len(listed), remote.LastError())
	}
}

// A delete reaches a terminal the lists left out. "Unknown" is told to the server as deleted, so it must be true: not while
// an owner that may have the terminal does not answer.
func TestRouterDeletesATerminalTheListLeftOut(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	oldGeneration, activeGeneration := generation(33), generation(34)
	old := authenticatedRouterOwner(t, oldGeneration, manager, workspace, shell)
	active := authenticatedRouterOwner(t, activeGeneration, manager, workspace, shell)
	closed := make([]session.Snapshot, session.MaxListedRecords+1)
	for i := range closed {
		closed[i] = session.Snapshot{ID: fmt.Sprintf("closed-%d", i), Name: "build", State: session.Closed, Generation: 1, Exit: &pty.ExitResult{ExitedAt: time.Unix(int64(i+1), 0)}}
	}
	old.Call = func(_ context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		if op == "List" {
			return json.Marshal(struct{ V0 []session.Snapshot }{session.WithoutOldestClosed(slices.Clone(closed))})
		}
		id, err := remoteSessionID(body)
		at := slices.IndexFunc(closed, func(s session.Snapshot) bool { return s.ID == id })
		if err != nil || op != "Delete" || at < 0 {
			return nil, errors.Join(err, session.ErrSessionUnknown)
		}
		closed = slices.Delete(closed, at, at+1)
		return json.RawMessage(`{}`), nil
	}
	owners := map[string]Owner{oldGeneration: old, activeGeneration: active}
	reachable := true
	ensure := ensureRouterOwner(owners)
	router, err := NewRouter(activeGeneration, owners, 8, func(ctx context.Context, generation string) (Owner, error) {
		if generation == oldGeneration && !reachable {
			return Owner{}, errors.New("owner does not start")
		}
		return ensure(ctx, generation)
	})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Delete("closed-0"); err != nil || len(closed) != session.MaxListedRecords {
		t.Fatalf("delete of a terminal the list left out: %v, the owner keeps %d", err, len(closed))
	}
	if err := remote.Delete("closed-0"); !errors.Is(err, session.ErrSessionUnknown) {
		t.Fatalf("delete of a terminal nobody has: %v", err)
	}
	reachable = false
	router.deleteArchived = func(context.Context, string) (workloadbridge.ArchiveDeletion, error) {
		return workloadbridge.ArchiveDeletion{Running: []string{oldGeneration}}, nil
	}
	if err := remote.Delete("closed-0"); err == nil || errors.Is(err, session.ErrSessionUnknown) {
		t.Fatalf("delete while an owner is out of reach: %v; want an error that does not say unknown", err)
	}
}

func newRouterTestManager(t *testing.T) (*session.Manager, string, string) {
	t.Helper()
	workspace := t.TempDir()
	adapter, err := pty.NewAdapter(workspace)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(session.ManagerConfig{
		Launch:             func(command pty.Command) (session.PTYProcess, error) { return adapter.Start(command) },
		MaxSessions:        8,
		MaxAttachments:     8,
		MaxInputDecisions:  64,
		HistoryBytes:       1 << 20,
		AttachmentBytes:    1 << 20,
		TerminationTimeout: 3 * time.Second,
		TerminationGrace:   100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	shell := "/bin/sh"
	if _, err := os.Stat(shell); err != nil {
		shell = "/usr/bin/sh"
	}
	return manager, workspace, shell
}

func authenticatedRouterOwner(t *testing.T, gen string, manager session.Service, workspace, shell string) Owner {
	t.Helper()
	descriptor := testOwnerDescriptor(t, gen, workspace, shell)
	identity := workloadbridge.OwnerIdentity{Schema: Schema, Generation: gen, ExecutableSHA256: descriptor.Source.SHA256}
	return Owner{
		Descriptor: descriptor,
		Identity:   identity,
		Call: func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
			return session.ServeRemoteCall(ctx, manager, op, body)
		},
	}
}

func testOwnerDescriptor(t *testing.T, gen, workspace, shell string) Descriptor {
	t.Helper()
	source := installsource.Source{
		Version:      "test",
		Platform:     runtime.GOOS,
		Architecture: runtime.GOARCH,
		SHA256:       strings.Repeat("a", 64),
		Length:       1,
		Distribution: installsource.Custom,
	}
	descriptor := Descriptor{
		Schema:      Schema,
		Generation:  gen,
		Instance:    "router-test-account",
		Source:      source,
		Executable:  shell,
		RuntimeRoot: filepath.Join(os.TempDir(), "paperboat-router-test-runtime"),
		Endpoint:    filepath.Join("/tmp", "pb-"+gen[:8]+".sock"),
		UID:         os.Geteuid(),
		GID:         os.Getegid(),
		Workspace:   workspace,
		Shell:       shell,
	}
	if err := descriptor.Validate(); err != nil {
		t.Fatalf("test descriptor: %v", err)
	}
	return descriptor
}

func ensureRouterOwner(owners map[string]Owner) Ensure {
	return func(_ context.Context, gen string) (Owner, error) {
		owner, ok := owners[gen]
		if !ok {
			return Owner{}, session.ErrOwnerUnavailable
		}
		return owner, nil
	}
}

func generation(value uint64) string { return fmt.Sprintf("%032x", value) }

func routerShellCommand(shell, workspace, script string) pty.Command {
	return pty.Command{
		Path:       shell,
		Args:       []string{"-c", script},
		Env:        []string{"PATH=/usr/bin:/bin", "TERM=xterm"},
		CWD:        workspace,
		Dimensions: pty.Dimensions{Columns: 80, Rows: 24},
	}
}

// F3-05 on Linux test machine: a host whose owner kept more closed records than the session limit refused every new
// terminal with resource_limit while no session was live. Closed records must not consume the limit.
func TestRouterAdmitsNewSessionsWhileClosedRecordsExceedTheLimit(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(41)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	router, err := NewRouter(gen, map[string]Owner{gen: {Descriptor: owner.Descriptor}}, 1, ensureRouterOwner(map[string]Owner{gen: owner}))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"closed-one", "closed-two", "live-three"} {
		created, err := remote.Create(context.Background(), session.CreateRequest{Name: name, Command: routerShellCommand(shell, workspace, "exec sleep 60")})
		if err != nil {
			t.Fatalf("create %s after closing the earlier ones: %v", name, err)
		}
		if name == "live-three" {
			break
		}
		if _, err := manager.Close(context.Background(), created.ID); err != nil {
			t.Fatalf("close %s: %v", name, err)
		}
	}
	if _, err := remote.Create(context.Background(), session.CreateRequest{Name: "over-limit", Command: routerShellCommand(shell, workspace, "exec sleep 60")}); !errors.Is(err, session.ErrResourceLimit) {
		t.Fatalf("a second live session must still be refused: %v", err)
	}
}

// F3-05 on three hosts: the 20th terminal was created but attaching to it was refused with
// resource_limit. A machine at its terminal ceiling attaches to every one of its sessions.
func TestRouterAttachesToEverySessionAtTheCeiling(t *testing.T) {
	const ceiling = 3
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(51)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	router, err := NewRouter(gen, map[string]Owner{gen: {Descriptor: owner.Descriptor}}, ceiling, ensureRouterOwner(map[string]Owner{gen: owner}))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < ceiling; i++ {
		created, err := remote.Create(context.Background(), session.CreateRequest{Name: fmt.Sprintf("ceiling-%d", i), Command: routerShellCommand(shell, workspace, "exec sleep 60")})
		if err != nil {
			t.Fatalf("create %d of %d: %v", i+1, ceiling, err)
		}
		ids = append(ids, created.ID)
	}
	for i, id := range ids {
		if _, err := remote.AttachLive(id, fmt.Sprintf("att_ceiling_%d", i)); err != nil {
			t.Fatalf("attach to session %d of %d at the ceiling: %v", i+1, ceiling, err)
		}
	}
	if _, err := remote.Create(context.Background(), session.CreateRequest{Name: "over-ceiling", Command: routerShellCommand(shell, workspace, "exec sleep 60")}); !errors.Is(err, session.ErrResourceLimit) {
		t.Fatalf("create past the ceiling: %v", err)
	}
	if got := len(manager.List()); got != ceiling {
		t.Fatalf("a refused create left %d sessions, want %d", got, ceiling)
	}
}

// A responsive active owner must serve new terminals even when another owner's
// health check or inventory never answers (the Linux test machine terminal regression).
func TestRouterHungOwnerDoesNotBlockFreshTerminals(t *testing.T) {
	for _, hang := range []string{"health", "List", "ResourceCounts"} {
		t.Run(hang, func(t *testing.T) {
			manager, workspace, shell := newRouterTestManager(t)
			oldGeneration, activeGeneration := generation(81), generation(82)
			active := authenticatedRouterOwner(t, activeGeneration, manager, workspace, shell)
			old := authenticatedRouterOwner(t, oldGeneration, manager, workspace, shell)
			recovered := false
			old.Call = func(ctx context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
				if op == hang && !recovered {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				if op == "List" {
					return json.RawMessage(`{"V0":[]}`), nil
				}
				return json.RawMessage(`{"V0":{}}`), nil
			}
			router, err := NewRouter(activeGeneration, map[string]Owner{oldGeneration: old, activeGeneration: active}, 8,
				func(ctx context.Context, gen string) (Owner, error) {
					if gen == activeGeneration {
						return active, nil
					}
					if hang == "health" && !recovered {
						<-ctx.Done()
						return Owner{}, ctx.Err()
					}
					return old, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if _, err := router.inspect(ctx, true); err != nil {
				t.Fatalf("hung %s hid the healthy owner: %v", hang, err)
			}
			remote, err := router.Service()
			if err != nil {
				t.Fatal(err)
			}
			created, err := remote.Create(ctx, session.CreateRequest{Name: "fresh", Command: routerShellCommand(shell, workspace, "exec sleep 60")})
			if err != nil {
				t.Fatalf("fresh terminal: %v", err)
			}
			if _, err := remote.AttachLive(created.ID, "fresh-attachment"); err != nil {
				t.Fatalf("attach fresh terminal: %v", err)
			}
			recovered = true
			router.mu.Lock()
			router.unavailable[oldGeneration] = time.Now().Add(-time.Second)
			router.mu.Unlock()
			image, err := router.inspect(ctx, true)
			if err != nil || image.owners[oldGeneration].Call == nil {
				t.Fatalf("responsive owner did not return after cooldown: %v", err)
			}
		})
	}
}

// A terminal created right after pair/boot left a running shell with no record (R-F21-164B): the owner had already
// started it when a concurrent owner change moved the router's revision, installIndex refused the new session, and the
// router returned the error without deleting what the owner now ran, so nobody could list, attach to or close it.
func TestCreateRefusedByTheIndexDeletesTheShellTheOwnerStarted(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(1)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	var router *Router
	call := owner.Call
	owner.Call = func(ctx context.Context, op string, body json.RawMessage) (json.RawMessage, error) {
		response, err := call(ctx, op, body)
		if op == "Create" { // an owner change lands while the owner starts the shell
			router.mu.Lock()
			router.revision++
			router.mu.Unlock()
		}
		return response, err
	}
	available := map[string]Owner{gen: owner}
	router, err := NewRouter(gen, map[string]Owner{gen: {Descriptor: owner.Descriptor}}, 2, ensureRouterOwner(available))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Create(context.Background(), session.CreateRequest{Name: "orphan-check", Command: routerShellCommand(shell, workspace, "exec sleep 60")}); !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("create refused by the index = %v, want %v", err, session.ErrOwnerUnavailable)
	}
	if left := manager.List(); len(left) != 0 {
		t.Fatalf("the owner still holds %d session(s) the router refused: %#v", len(left), left)
	}
}

// A worker restarted mid-typing is a new router over the same owner: the owner's memory alone answers a resent key, so
// none is typed twice and the next ones go through.
func TestKeysAreTypedOnceAcrossAWorkerRestart(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(41)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	worker := func() *session.RemoteManager {
		t.Helper()
		router, err := NewRouter(gen, map[string]Owner{gen: {Descriptor: owner.Descriptor}}, 8, ensureRouterOwner(map[string]Owner{gen: owner}))
		if err != nil {
			t.Fatal(err)
		}
		remote, err := router.Service()
		if err != nil {
			t.Fatal(err)
		}
		return remote
	}
	before := worker()
	typed := filepath.Join(workspace, "typed")
	created, err := before.Create(t.Context(), session.CreateRequest{Name: "typing", Command: routerShellCommand(shell, workspace, "exec cat > typed")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := before.AttachLive(created.ID, "att"); err != nil {
		t.Fatal(err)
	}
	want := ""
	write := func(remote *session.RemoteManager, sequence uint64) {
		t.Helper()
		key := session.InputKey{ClientID: "cli", AttachmentID: "att", Generation: created.Generation, InputSequence: sequence}
		decision, err := remote.Write(created.ID, key, fmt.Appendf(nil, "%d\n", sequence))
		if err != nil || decision.Status != session.InputAccepted {
			t.Fatalf("key %d: %+v, %v", sequence, decision, err)
		}
	}
	for sequence := uint64(1); sequence <= 20; sequence++ {
		write(before, sequence)
		want += fmt.Sprintf("%d\n", sequence)
	}
	after := worker()
	last, err := after.InputSequence(created.ID, "cli", "att", created.Generation)
	if err != nil || last != 20 {
		t.Fatalf("last sequence after the restart = %d, %v", last, err)
	}
	write(after, 20) // its answer was lost with the old worker
	for sequence := uint64(21); sequence <= 30; sequence++ {
		write(after, sequence)
		want += fmt.Sprintf("%d\n", sequence)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _ := os.ReadFile(typed)
		if string(got) == want {
			return
		}
		if len(got) > len(want) || time.Now().After(deadline) {
			t.Fatalf("typed %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pb connect --record: the recording request of a create and a restart reaches the owner that starts the shell. This
// owner cannot record, so it refuses instead of starting an unrecorded shell.
func TestRouterCarriesTheRecordingRequestToTheOwner(t *testing.T) {
	manager, workspace, shell := newRouterTestManager(t)
	gen := generation(1)
	owner := authenticatedRouterOwner(t, gen, manager, workspace, shell)
	router, err := NewRouter(gen, map[string]Owner{gen: {Descriptor: owner.Descriptor}}, 2, ensureRouterOwner(map[string]Owner{gen: owner}))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	record := recordings.WithRequest(context.Background(), &recordings.StartRequest{TeamID: "team_1", Trigger: recordings.TriggerManual, ActorAccountID: "acct_1"})
	request := session.CreateRequest{Name: "recorded", Command: routerShellCommand(shell, workspace, "exec sleep 60")}
	if _, err := remote.Create(record, request); !errors.Is(err, session.ErrRecordingUnavailable) {
		t.Fatalf("create: %v", err)
	}
	created, err := remote.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Close(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.RestartContext(record, created.ID); !errors.Is(err, session.ErrRecordingUnavailable) {
		t.Fatalf("restart: %v", err)
	}
}
