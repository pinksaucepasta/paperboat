package recordings

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// On a server without plans personal recordings, and a team's without a bucket, are archived in the server's storage and
// pruned from it; with plans a personal recording stays on its machine.
func TestPostgresRecordingsOnTheServersStorage(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var deleted []string
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete && r.Host == "files.example.test" {
			deleted = append(deleted, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s3.Close)
	endpoint := "https://files.example.test"
	own := &teambucket.ServerStorage{Config: config.Diagnostics{ObjectEndpoint: endpoint, ObjectRegion: "test-region", ObjectBucket: "server-bucket", ForcePathStyle: true},
		AccessKey: "server-access", SecretKey: "server-secret", Client: ownstorage.Client(endpoint, strings.TrimPrefix(s3.URL, "http://"), 10*time.Second)}

	// A personal machine of the member records under their own workspace.
	machine := "mown_" + f.member
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'own','linux','amd64','/w','online','occupied',true)`, machine, f.member)
	scope := recording.PersonalScope(f.member)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.session_recordings WHERE team_id=$1`, `DELETE FROM paperboat.user_machines WHERE user_id=substr($1, 10)`} {
			_, _ = f.store.SQL().ExecContext(context.Background(), q, scope)
		}
	})
	recID := "rec_" + uuid.NewString()
	now := time.Now().UTC()
	apply := func(kind string, r recording.Report) {
		t.Helper()
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, machine, kind, r) }); err != nil {
			t.Fatal(err)
		}
	}
	apply(recording.KindStarted, recording.Report{RecordingID: recID, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now})
	apply(recording.KindStopped, recording.Report{RecordingID: recID, Reason: recording.ReasonSessionEnded, Bytes: 4096, Segments: 2, EndedAt: now})
	request := shared.UploadRequest{Segments: []shared.Segment{{Index: 0, Bytes: 100, SHA256: strings.Repeat("ab", 32)}}}

	planned := teambucket.New(f.store, "test-bucket-custody-key")
	f.s.SetBuckets(planned)
	if _, err := f.s.UploadURLs(f.ctx, machine, recID, request); !errors.Is(err, ErrPersonal) {
		t.Fatalf("upload of a personal recording with plans = %v", err)
	}
	if err := f.s.Archived(f.ctx, machine, recID, 1); !errors.Is(err, ErrPersonal) || archivedOf(t, f, recID) != 0 {
		t.Fatalf("archived report with plans = %v", err)
	}

	bare := teambucket.New(f.store, "test-bucket-custody-key")
	bare.WithoutPlans(nil)
	f.s.SetBuckets(bare)
	// No storage at all: not "personal", which the machine would take as never.
	if _, err := f.s.UploadURLs(f.ctx, machine, recID, request); !errors.Is(err, ErrNoBucket) {
		t.Fatalf("upload with no storage = %v", err)
	}

	without := teambucket.New(f.store, "test-bucket-custody-key")
	without.WithoutPlans(own)
	f.s.SetBuckets(without)
	urls, err := f.s.UploadURLs(f.ctx, machine, recID, request)
	if err != nil || len(urls.Uploads) != 1 || !strings.HasPrefix(urls.Uploads[0].URL, endpoint+"/server-bucket/workspaces/") || !strings.Contains(urls.Uploads[0].URL, "/v1/recordings/"+recID+"/000000.seg") {
		t.Fatalf("personal upload = %+v, %v", urls, err)
	}
	if err := f.s.Archived(f.ctx, machine, recID, 2); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket})
	if err != nil || len(out.Segments) != 2 || !out.Final {
		t.Fatalf("personal archive replay = %+v, %v", out, err)
	}
	if _, err := f.s.Replay(f.ctx, f.owner, recID, recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account's replay = %v", err)
	}
	f.exec(`UPDATE paperboat.session_recordings SET started_at = now() - interval '61 days' WHERE id = $1`, recID)
	f.s.cfg.BucketRetentionDays = 60
	if err := f.s.PruneArchive(f.ctx); err != nil || archivedOf(t, f, recID) != 0 || len(deleted) != 2 {
		t.Fatalf("prune of personal default storage: %v, archived %d, deleted %v", err, archivedOf(t, f, recID), deleted)
	}
}
