package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// fakeConflictClient answers status reads and resolve requests from scripts, recording every resolve request.
type fakeConflictClient struct {
	statuses []api.ConfigSyncStatus
	resolves []error
	reads    int
	posts    []api.ConfigConflictRequest
}

func (f *fakeConflictClient) ConfigSyncStatus(context.Context) (api.ConfigSyncStatus, error) {
	i := f.reads
	if i >= len(f.statuses) {
		i = len(f.statuses) - 1
	}
	f.reads++
	return f.statuses[i], nil
}

func (f *fakeConflictClient) ResolveConfigConflict(_ context.Context, machineID string, request api.ConfigConflictRequest) (api.ConfigOperation, error) {
	f.posts = append(f.posts, request)
	err := f.resolves[len(f.posts)-1]
	if err != nil {
		return api.ConfigOperation{}, err
	}
	return api.ConfigOperation{ID: "op_" + machineID, Path: request.Path, Action: request.Action}, nil
}

func conflictStatus(revision string, conflicted bool) api.ConfigSyncStatus {
	env := api.ConfigSyncEnvironmentState{EnvironmentID: "env_1", Alias: "laptop", RemoteRevision: "remote_1", AssignmentVersion: 3}
	if conflicted {
		env.Conflicts = []api.ConfigSyncPathSummary{{Path: "cfg/settings.json", Reason: "concurrent_update", Revision: revision}}
	}
	return api.ConfigSyncStatus{Environments: []api.ConfigSyncEnvironmentState{env}}
}

func staleErr() error {
	return &api.APIError{Status: 409, Code: "conflict_resolution_stale"}
}

// The user edited the file, the daemon re-reported the conflict with a new revision, and the first POST was stale.
func TestConfigConflictResolveRetriesStaleWithFreshRevision(t *testing.T) {
	fake := &fakeConflictClient{
		statuses: []api.ConfigSyncStatus{conflictStatus("rev_old", true), conflictStatus("rev_new", true)},
		resolves: []error{staleErr(), nil},
	}
	result, err := resolveConfigConflict(context.Background(), fake, "env_1", "cfg/settings.json", "keep_local")
	if err != nil {
		t.Fatalf("resolve error = %v, want success on the retry", err)
	}
	if result.alreadyResolved || result.operation.ID == "" || result.alias != "laptop" {
		t.Fatalf("result = %+v, want a queued operation on laptop", result)
	}
	if len(fake.posts) != 2 || fake.posts[0].ConflictRevision != "rev_old" || fake.posts[1].ConflictRevision != "rev_new" {
		t.Fatalf("posts = %+v, want the retry to carry rev_new", fake.posts)
	}
}

// When the stale answer comes after the path was already resolved elsewhere, the command reports that, not an error.
func TestConfigConflictResolveReportsAlreadyResolvedWhenPathGone(t *testing.T) {
	fake := &fakeConflictClient{
		statuses: []api.ConfigSyncStatus{conflictStatus("rev_old", true), conflictStatus("", false)},
		resolves: []error{staleErr()},
	}
	result, err := resolveConfigConflict(context.Background(), fake, "env_1", "cfg/settings.json", "keep_local")
	if err != nil {
		t.Fatalf("resolve error = %v, want already resolved", err)
	}
	if !result.alreadyResolved || len(fake.posts) != 1 {
		t.Fatalf("result = %+v posts = %d, want alreadyResolved after one stale POST", result, len(fake.posts))
	}
}

// Every attempt stale: the user is told to run the command again rather than shown the bare API code.
func TestConfigConflictResolveGivesUpWithClearMessage(t *testing.T) {
	fake := &fakeConflictClient{
		statuses: []api.ConfigSyncStatus{conflictStatus("rev_1", true), conflictStatus("rev_2", true), conflictStatus("rev_3", true)},
		resolves: []error{staleErr(), staleErr(), staleErr()},
	}
	_, err := resolveConfigConflict(context.Background(), fake, "env_1", "cfg/settings.json", "keep_local")
	if err == nil || !strings.Contains(err.Error(), "the file changed while resolving; run the command again") {
		t.Fatalf("error = %v, want the run-again message", err)
	}
	if len(fake.posts) != conflictResolveAttempts {
		t.Fatalf("posts = %d, want %d attempts", len(fake.posts), conflictResolveAttempts)
	}
}

// Other API errors are not retried.
func TestConfigConflictResolveDoesNotRetryOtherErrors(t *testing.T) {
	other := &api.APIError{Status: 500, Code: "internal_error"}
	fake := &fakeConflictClient{
		statuses: []api.ConfigSyncStatus{conflictStatus("rev_1", true)},
		resolves: []error{other},
	}
	_, err := resolveConfigConflict(context.Background(), fake, "env_1", "cfg/settings.json", "keep_local")
	if !errors.Is(err, other) || len(fake.posts) != 1 {
		t.Fatalf("error = %v posts = %d, want the original error after one attempt", err, len(fake.posts))
	}
}
