package recordingcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

func TestUploadURLsAnswersAreDecodedAndNoBucketIsNamed(t *testing.T) {
	var asked teambucket.UploadRequest
	fetcher, proofs := newFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == teambucket.UploadURLsPath("rec_1") {
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&asked) != nil {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": teambucket.UploadURLs{Uploads: []teambucket.Authority{{URL: "https://bucket.example.test/a", Headers: map[string]string{"h": "v"}}}}})
			return
		}
		w.WriteHeader(http.StatusConflict)
		if r.URL.Path == teambucket.UploadURLsPath("rec_personal") {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": teambucket.CodePersonal}})
		}
		if strings.Contains(r.URL.Path, "rec_restart") {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": teambucket.CodeRestart}})
		}
	})
	got, err := fetcher.UploadURLs(context.Background(), "rec_1", []teambucket.Segment{{Index: 4, Bytes: 9}})
	if err != nil || len(got) != 1 || got[0].Headers["h"] != "v" || len(asked.Segments) != 1 || asked.Segments[0].Index != 4 || len(proofs.bodies) != 1 || len(proofs.bodies[0]) == 0 {
		t.Fatalf("uploads %+v asked %+v proof bodies %d, %v", got, asked, len(proofs.bodies), err)
	}
	if _, err := fetcher.UploadURLs(context.Background(), "rec_2", nil); !errors.Is(err, ErrNoBucket) {
		t.Fatalf("a team without a bucket = %v", err)
	}
	if _, err := fetcher.UploadURLs(context.Background(), "rec_personal", nil); !errors.Is(err, ErrPersonal) {
		t.Fatalf("a personal recording = %v", err)
	}
	if _, err := fetcher.UploadURLs(context.Background(), "rec_restart", nil); !errors.Is(err, ErrRestart) {
		t.Fatalf("a changed storage = %v", err)
	}
	if err := fetcher.Archived(context.Background(), "rec_restart", 3); !errors.Is(err, ErrRestart) {
		t.Fatalf("a report after the storage changed = %v", err)
	}
}

type fakeArchive struct {
	asked    []int // segments per UploadURLs call
	archived []int
	noBucket bool
	personal string // this recording is personal
	refused  int    // answers without uploads
	restart  bool   // the storage changed: only an upload from the first segment is taken
}

func (a *fakeArchive) UploadURLs(_ context.Context, id string, segments []teambucket.Segment) ([]teambucket.Authority, error) {
	if id == a.personal {
		a.refused++
		return nil, ErrPersonal
	}
	if a.noBucket {
		a.refused++
		return nil, ErrNoBucket
	}
	if a.restart && segments[0].Index > 0 {
		return nil, ErrRestart
	}
	a.restart = false
	a.asked = append(a.asked, len(segments))
	out := make([]teambucket.Authority, len(segments))
	for i, s := range segments {
		out[i] = teambucket.Authority{URL: fmt.Sprintf("https://bucket.example.test/%s/%d", id, s.Index)}
	}
	return out, nil
}
func (a *fakeArchive) Archived(_ context.Context, _ string, n int) error {
	if a.restart {
		return ErrRestart
	}
	a.archived = append(a.archived, n)
	return nil
}

// Closed segments reach the bucket in order, at most a batch per request, the position survives, a failed upload
// resumes where it stopped with a growing wait.
func TestArchiveCopiesClosedSegmentsInOrderAndResumes(t *testing.T) {
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{{ID: "rec_a", TeamID: "team_1", Segments: 20}, {ID: "rec_b", TeamID: "team_1", Segments: 2}}}
	controller, _ := testController(t, policyWith(1, newKey(t, "team_1", 1, nil).key), sessions)
	archive := &fakeArchive{}
	var puts []string
	failAt := ""
	controller.config.Archive = archive
	controller.config.Put = func(_ context.Context, u teambucket.Authority, data []byte) error {
		if u.URL == failAt {
			return errors.New("bucket down")
		}
		puts = append(puts, u.URL)
		return nil
	}
	now := time.Now()
	controller.config.Now = func() time.Time { return now }

	failAt = "https://bucket.example.test/rec_a/18" // rec_b is the newer recording; the oldest (last) is uploaded first
	sessions.metas = []recordings.Meta{{ID: "rec_b", TeamID: "team_1", Segments: 2}, {ID: "rec_a", TeamID: "team_1", Segments: 20}}
	controller.archive(context.Background())
	if controller.archivedCount("rec_a") != 16 || controller.archivedCount("rec_b") != 0 || len(puts) != 18 {
		t.Fatalf("after a failure: a=%d b=%d puts=%d", controller.archivedCount("rec_a"), controller.archivedCount("rec_b"), len(puts))
	}
	if !controller.config.Now().Before(controller.archives["team_1"].next) || controller.archives["team_1"].failures != 1 {
		t.Fatalf("no backoff: next %v failures %d", controller.archives["team_1"].next, controller.archives["team_1"].failures)
	}
	controller.archive(context.Background()) // inside the wait: nothing happens
	if len(puts) != 18 {
		t.Fatal("retried before its wait")
	}
	now = now.Add(time.Hour)
	failAt = ""
	puts = nil
	controller.archive(context.Background())
	if controller.archivedCount("rec_a") != 20 || controller.archivedCount("rec_b") != 2 || len(puts) != 6 || puts[0] != "https://bucket.example.test/rec_a/16" {
		t.Fatalf("resume: a=%d b=%d puts=%v", controller.archivedCount("rec_a"), controller.archivedCount("rec_b"), puts)
	}
	if fmt.Sprint(archive.archived) != "[16 20 2]" || controller.archives["team_1"].failures != 0 {
		t.Fatalf("archived reports %v failures %d", archive.archived, controller.archives["team_1"].failures)
	}
	// The position is in the ledger file: a new controller on the same file does not upload again.
	reopened, err := openLedger(controller.ledger.path)
	if err != nil || reopened.Archived["rec_a"] != 20 {
		t.Fatalf("ledger %+v %v", reopened, err)
	}

	// After a change of the server's storage a recording that is not all copied goes again from its first segment.
	sessions.metas = []recordings.Meta{{ID: "rec_b", TeamID: "team_1", Segments: 3}}
	archive.restart, puts = true, nil
	controller.archive(context.Background())
	if controller.archivedCount("rec_b") != 3 || len(puts) != 3 || puts[0] != "https://bucket.example.test/rec_b/0" {
		t.Fatalf("after a storage change: b=%d puts=%v", controller.archivedCount("rec_b"), puts)
	}

	// A recording pruned for quota before it was copied is given up on, not retried forever.
	sessions.metas = []recordings.Meta{{ID: "rec_pruned", TeamID: "team_1", Segments: 3}}
	archive.asked = nil
	controller.archive(context.Background())
	if controller.archivedCount("rec_pruned") != 3 || len(archive.asked) != 0 || controller.archives["team_1"].failures != 0 {
		t.Fatalf("a pruned recording: archived %d asked %v failures %d", controller.archivedCount("rec_pruned"), archive.asked, controller.archives["team_1"].failures)
	}
}

// A machine asks once and then no more for what no bucket takes: a personal recording for good, without holding up the
// team's newer ones, and a team without a bucket until the recording policy is announced again.
func TestArchiveStopsAskingWithoutABucket(t *testing.T) {
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{}, metas: []recordings.Meta{{ID: "rec_team", TeamID: "team_1", Segments: 1}, {ID: "rec_mine", TeamID: "personal:me", Segments: 2}}}
	controller, _ := testController(t, policyWith(1, newKey(t, "team_1", 1, nil).key), sessions)
	archive := &fakeArchive{personal: "rec_mine", noBucket: true}
	controller.config.Archive = archive
	controller.config.Put = func(context.Context, teambucket.Authority, []byte) error { return nil }
	now := time.Now()
	controller.config.Now = func() time.Time { return now }
	pass := func(refused, archived int) {
		t.Helper()
		now = now.Add(24 * time.Hour)
		controller.archive(context.Background())
		if archive.refused != refused || controller.archivedCount("rec_team") != archived || controller.archives["team_1"].failures != 0 {
			t.Fatalf("refused %d, team segments copied %d, failures %d; want %d, %d, 0", archive.refused, controller.archivedCount("rec_team"), controller.archives["team_1"].failures, refused, archived)
		}
	}
	pass(2, 0) // one answer for each
	sessions.metas[1].Segments = 9
	pass(2, 0)
	controller.refreshPolicy(context.Background())
	pass(3, 0) // the team's again, the personal one's never
	archive.noBucket = false
	pass(3, 0)
	controller.refreshPolicy(context.Background())
	pass(3, 1)
}
