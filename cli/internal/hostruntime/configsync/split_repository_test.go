package configsync

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestSplitRepositoryAppliesPullThenPreparesAgainstPushHead(t *testing.T) {
	events := []string{}
	pull := &observingRepository{fakeRepository: &fakeRepository{events: &events, fetches: []RemoteSnapshot{{Revision: "pull-head"}}, prepared: PreparedPublication{ExpectedRemoteRevision: "pull-head", CommitID: "pull-head"}}}
	push := &fakeRepository{events: &events, fetches: []RemoteSnapshot{{Revision: "push-head"}}, prepared: PreparedPublication{ExpectedRemoteRevision: "push-head", CommitID: "push-next", HasChanges: true}}
	repository := &SplitRepository{Pull: pull, Push: push}
	remote, err := repository.Fetch(context.Background())
	if err != nil || remote.Revision != "push-head" {
		t.Fatalf("remote=%+v err=%v", remote, err)
	}
	prepared, err := repository.Reconcile(context.Background(), remote)
	if err != nil || prepared.CommitID != "push-next" {
		t.Fatalf("prepared=%+v err=%v", prepared, err)
	}
	if !reflect.DeepEqual(events, []string{"fetch", "fetch", "reconcile:pull-head", "reconcile:push-head"}) {
		t.Fatalf("events=%v", events)
	}
	if !reflect.DeepEqual(pull.committed, []string{"pull-head:pull-head"}) {
		t.Fatalf("pull baseline=%v", pull.committed)
	}
}

type forcePushPull struct {
	*observingRepository
	pending string
	err     error
}

func (r *forcePushPull) ForcePushPendingForOtherHalf(context.Context) (string, error) {
	return r.pending, r.err
}

// P-11 (G-22 windows): with a force push of the whole configuration pending, the pull half pulled a newer
// repository version over the machine files first and the push half then had nothing to publish. The pull
// half now sits that pass out, its baseline untouched.
func TestSplitRepositorySkipsThePullWhileAForcePushIsPending(t *testing.T) {
	for _, test := range []struct {
		name    string
		pending string
		want    []string
	}{
		{"force push pending", "force", []string{"reconcile:push-head"}},
		{"nothing pending", "", []string{"reconcile:pull-head", "reconcile:push-head"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			events := []string{}
			pull := &forcePushPull{observingRepository: &observingRepository{fakeRepository: &fakeRepository{events: &events, prepared: PreparedPublication{ExpectedRemoteRevision: "pull-head", CommitID: "pull-head"}}}, pending: test.pending}
			push := &fakeRepository{events: &events, prepared: PreparedPublication{ExpectedRemoteRevision: "push-head", CommitID: "push-next", HasChanges: true}}
			repository := &SplitRepository{Pull: pull, Push: push, pullRemote: RemoteSnapshot{Revision: "pull-head"}}
			prepared, err := repository.Reconcile(context.Background(), RemoteSnapshot{Revision: "push-head"})
			if err != nil || prepared.CommitID != "push-next" {
				t.Fatalf("prepared=%+v err=%v", prepared, err)
			}
			if !reflect.DeepEqual(events, test.want) {
				t.Fatalf("events=%v, want %v", events, test.want)
			}
			if test.pending != "" && len(pull.committed) != 0 {
				t.Fatalf("the skipped pull half committed a baseline: %v", pull.committed)
			}
		})
	}
	// A push half that never carries the force out stops the pull for a bounded number of passes only.
	events := []string{}
	pull := &forcePushPull{observingRepository: &observingRepository{fakeRepository: &fakeRepository{events: &events, prepared: PreparedPublication{ExpectedRemoteRevision: "pull-head", CommitID: "pull-head"}}}, pending: "stuck"}
	repository := &SplitRepository{Pull: pull, Push: &fakeRepository{events: &events}, pullRemote: RemoteSnapshot{Revision: "pull-head"}}
	for pass := 0; pass <= forcePushPullSkips; pass++ {
		if _, err := repository.Reconcile(context.Background(), RemoteSnapshot{Revision: "push-head"}); err != nil {
			t.Fatal(err)
		}
	}
	if pulls := len(pull.committed); pulls != 1 {
		t.Fatalf("after %d passes with a stuck force push the pull ran %d times, want once", forcePushPullSkips+1, pulls)
	}
	events = []string{}
	failure := errors.New("pending unavailable")
	pull = &forcePushPull{observingRepository: &observingRepository{fakeRepository: &fakeRepository{events: &events}}, err: failure}
	repository = &SplitRepository{Pull: pull, Push: &fakeRepository{events: &events}, pullRemote: RemoteSnapshot{Revision: "pull-head"}}
	if _, err := repository.Reconcile(context.Background(), RemoteSnapshot{Revision: "push-head"}); !errors.Is(err, failure) || len(events) != 0 {
		t.Fatalf("an unreadable resolution list must fail the pass before anything runs: %v %v", err, events)
	}
}
