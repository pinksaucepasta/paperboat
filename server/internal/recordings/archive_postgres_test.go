package recordings

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// fakeBucket is a team bucket in memory: it presigns URLs naming the key and records what is deleted.
type fakeBucket struct {
	prefix    string // "none": the team has no bucket
	deleted   []string
	deleteErr error
	getURL    string // when set, PresignGet returns it for every key
}

func (b *fakeBucket) ServerStore(context.Context, *db.Tx, string) (teambucket.ObjectStore, error) {
	return nil, teambucket.ErrNotFound
}

func (b *fakeBucket) OwnStore(context.Context, *db.Tx, string) (teambucket.ObjectStore, error) {
	if b.prefix == "none" {
		return nil, teambucket.ErrNotFound
	}
	return b, nil
}
func (b *fakeBucket) Config() shared.Config { return shared.Config{Prefix: b.prefix} }
func (b *fakeBucket) PresignPut(_ context.Context, key string, size int64, digest string, _ time.Duration) (shared.Authority, error) {
	return shared.Authority{URL: "https://bucket.example.test/" + key + "?put", Headers: map[string]string{"x-amz-checksum-sha256": digest}}, nil
}
func (b *fakeBucket) PresignGet(_ context.Context, key string, _ time.Duration) (shared.Authority, error) {
	if b.getURL != "" {
		return shared.Authority{URL: b.getURL}, nil
	}
	return shared.Authority{URL: "https://bucket.example.test/" + key + "?get"}, nil
}
func (b *fakeBucket) DefaultStorage(context.Context, *db.Tx) (bool, error) { return false, nil }

func (b *fakeBucket) Delete(_ context.Context, key string) error {
	if b.deleteErr != nil {
		return b.deleteErr
	}
	b.deleted = append(b.deleted, key)
	return nil
}

// The archive in the team bucket: upload URLs only for the recording's own machine and only when the team chose the
// bucket for recordings, a monotonic archived count, a bucket replay that needs no machine and is audited first, and
// retention that deletes the segments and forgets them.
func TestPostgresRecordingsArchive(t *testing.T) {
	f := newFixture(t)
	recID := "rec_" + uuid.NewString() // unique: another test's cleanup must not matter
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	apply := func(machine, kind string, r recording.Report) {
		t.Helper()
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, machine, kind, r) }); err != nil {
			t.Fatal(err)
		}
	}
	apply(f.prod, recording.KindStarted, recording.Report{RecordingID: recID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now})
	apply(f.prod, recording.KindStopped, recording.Report{RecordingID: recID, Reason: recording.ReasonSessionEnded, Bytes: 4096, Segments: 3, EndedAt: now})

	digest := strings.Repeat("ab", 32)
	request := shared.UploadRequest{Segments: []shared.Segment{{Index: 0, Bytes: 100, SHA256: digest}, {Index: 1, Bytes: 200, SHA256: digest}}}

	// No bucket: nothing to upload to.
	f.s.SetBuckets(&fakeBucket{prefix: "none"})
	if _, err := f.s.UploadURLs(f.ctx, f.prod, recID, request); !errors.Is(err, ErrNoBucket) {
		t.Fatalf("upload without a bucket = %v", err)
	}
	bucket := &fakeBucket{prefix: "paperboat"}
	f.s.SetBuckets(bucket)
	if _, err := f.s.UploadURLs(f.ctx, f.dev, recID, request); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another machine's upload = %v", err)
	}
	if _, err := f.s.UploadURLs(f.ctx, f.prod, recID, shared.UploadRequest{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty upload request = %v", err)
	}
	urls, err := f.s.UploadURLs(f.ctx, f.prod, recID, request)
	if err != nil || len(urls.Uploads) != 2 || !strings.HasSuffix(strings.Split(urls.Uploads[1].URL, "?")[0], "paperboat/v1/recordings/"+recID+"/000001.seg") || urls.Uploads[0].Headers["x-amz-checksum-sha256"] != digest {
		t.Fatalf("uploads = %+v, %v", urls, err)
	}

	// The archived count only grows, and only its own machine moves it.
	if err := f.s.Archived(f.ctx, f.dev, recID, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another machine's report = %v", err)
	}
	for _, n := range []int{2, 1} {
		if err := f.s.Archived(f.ctx, f.prod, recID, n); err != nil {
			t.Fatal(err)
		}
	}
	list, err := f.s.List(f.ctx, f.owner, f.team, Filter{})
	if err != nil || len(list.Recordings) != 1 || list.Recordings[0].ArchivedSegments != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Bucket replay: a viewer with the rule, audited, one download per archived segment, not final (3 of 2 here).
	if _, err := f.s.Replay(f.ctx, f.bo, recID, recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-viewer bucket replay = %v", err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket, CLIClientSessionID: "cli_" + f.member}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bucket replay with a client field = %v", err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket})
	if err != nil || out.Source != recording.SourceBucket || len(out.Segments) != 2 || out.Final || out.Ticket != "" || out.KeyGeneration != 1 || out.ViewerKey.Generation != 1 {
		t.Fatalf("bucket replay = %+v, %v", out, err)
	}
	if !strings.HasSuffix(strings.Split(out.Segments[1].URL, "?")[0], "/000001.seg") || !strings.HasSuffix(out.Segments[1].URL, "?get") {
		t.Fatalf("segment urls = %+v", out.Segments)
	}
	// Asked for the whole recording, an unfinished copy is refused, and a refusal is no replay in the audit log.
	whole := recording.ReplayRequest{Source: recording.SourceBucket, Complete: true}
	if _, err := f.s.Replay(f.ctx, f.member, recID, whole); !errors.Is(err, ErrNotArchived) {
		t.Fatalf("an unfinished copy asked for as whole = %v", err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Complete: true, CLIClientSessionID: "cli_" + f.member}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("complete without the bucket = %v", err)
	}
	var audited int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='recording.replayed' AND resource_id=$1 AND actor_user_id=$2 AND metadata->>'source'='bucket'`, f.team, f.member).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("bucket replay audit events = %d, %v", audited, err)
	}
	if err := f.s.Archived(f.ctx, f.prod, recID, 3); err != nil {
		t.Fatal(err)
	}
	if out, err = f.s.Replay(f.ctx, f.member, recID, whole); err != nil || !out.Final || len(out.Segments) != 3 {
		t.Fatalf("complete archive = %+v, %v", out, err)
	}

	// A recording deleted from its machine takes no further reports.
	// The machine's copy is deleted and the machine is gone: the archive still plays, the machine path does not.
	apply(f.prod, recording.KindDeleted, recording.Report{RecordingID: recID, Reason: recording.ReasonRetention})
	if err := f.s.Archived(f.ctx, f.prod, recID, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted recording took a report: %v", err)
	}
	f.exec(`UPDATE paperboat.user_machines SET revoked_at = now() WHERE id = $1`, f.prod)
	if _, err := f.s.Replay(f.ctx, f.member, recID, f.native()); !errors.Is(err, ErrDeleted) {
		t.Fatalf("machine replay of a deleted recording = %v", err)
	}
	if out, err = f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket}); err != nil || len(out.Segments) != 3 {
		t.Fatalf("archive replay after the machine is gone = %+v, %v", out, err)
	}
	if _, err := f.s.Replay(f.ctx, f.member, "rec_ffffffff-ffff-4fff-8fff-ffffffffffff", recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown recording = %v", err)
	}

	// Retention: past the bucket window the segments are deleted and forgotten; a failed delete keeps them for next time.
	f.exec(`UPDATE paperboat.session_recordings SET started_at = now() - interval '61 days' WHERE id = $1`, recID)
	f.s.cfg.BucketRetentionDays = 60
	// A team that no longer has a bucket is skipped: its row keeps pointing at objects Paperboat cannot reach.
	if err := f.s.PruneArchive(f.ctx); err != nil || archivedOf(t, f, recID) != 3 || len(bucket.deleted) != 0 {
		t.Fatalf("a team without a bucket was pruned: %v archived %d deleted %v", err, archivedOf(t, f, recID), bucket.deleted)
	}
	f.exec(`INSERT INTO paperboat.team_buckets(team_id,endpoint,region,bucket,prefix,access_key_id,secret,checked_at)
 VALUES($1,'https://s3.example.test','us-east-1','team-bucket','paperboat','AKIAEXAMPLE',decode('00','hex'),now())`, f.team)
	bucket.deleteErr = errors.New("bucket down")
	if err := f.s.PruneArchive(f.ctx); err == nil {
		t.Fatal("a failed delete was swallowed")
	}
	if n := archivedOf(t, f, recID); n != 3 {
		t.Fatalf("archived after a failed delete = %d", n)
	}
	bucket.deleteErr = nil
	if err := f.s.PruneArchive(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(bucket.deleted) != 3 || !strings.HasSuffix(bucket.deleted[0], "paperboat/v1/recordings/"+recID+"/000002.seg") || archivedOf(t, f, recID) != 0 {
		t.Fatalf("deleted %v, archived %d", bucket.deleted, archivedOf(t, f, recID))
	}
	if _, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNotArchived) {
		t.Fatalf("pruned archive replay = %v", err)
	}
}

func archivedOf(t *testing.T, f *fixture, id string) int {
	t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT archived_segments FROM paperboat.session_recordings WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A minute-segmented long recording has more than 4096 segments: the archive replays every one.
func TestPostgresRecordingsArchiveReplaysPastFourThousandSegments(t *testing.T) {
	f := newFixture(t)
	recID := "rec_" + uuid.NewString()
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const segments = 4097
	started := recording.Report{RecordingID: recID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, f.prod, recording.KindStarted, started)
	}); err != nil {
		t.Fatal(err)
	}
	stopped := recording.Report{RecordingID: recID, Reason: recording.ReasonSessionEnded, Bytes: segments, Segments: segments, EndedAt: now}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, f.prod, recording.KindStopped, stopped)
	}); err != nil {
		t.Fatal(err)
	}
	f.s.SetBuckets(&fakeBucket{prefix: "paperboat"})
	if err := f.s.Archived(f.ctx, f.prod, recID, segments); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket})
	if err != nil || len(out.Segments) != segments || !out.Final {
		t.Fatalf("replay of %d segments = %d segments, final %v, %v", segments, len(out.Segments), out.Final, err)
	}
}

// The bucket replay answers with one presigned URL per segment; past the response bound it is refused whole, not truncated.
func TestPostgresRecordingsArchiveReplayRefusedPastByteBound(t *testing.T) {
	f := newFixture(t)
	recID := "rec_" + uuid.NewString()
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const segments = 2
	started := recording.Report{RecordingID: recID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, f.prod, recording.KindStarted, started)
	}); err != nil {
		t.Fatal(err)
	}
	stopped := recording.Report{RecordingID: recID, Reason: recording.ReasonSessionEnded, Bytes: segments, Segments: segments, EndedAt: now}
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return ApplyReportTx(ctx, tx, f.prod, recording.KindStopped, stopped)
	}); err != nil {
		t.Fatal(err)
	}
	half := connectorprotocol.MaximumSnapshotBytes/2 + 1
	f.s.SetBuckets(&fakeBucket{prefix: "paperboat", getURL: strings.Repeat("u", half)})
	if err := f.s.Archived(f.ctx, f.prod, recID, segments); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.Replay(f.ctx, f.member, recID, recording.ReplayRequest{Source: recording.SourceBucket})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "archive replay") {
		t.Fatalf("over-bound archive replay = %v, want ErrInvalid naming the archive replay step", err)
	}
	if len(out.Segments) != 0 {
		t.Fatalf("refused archive replay returned %d URLs, want none", len(out.Segments))
	}
}

// A machine that claims far more archived segments than it ever had must not stall retention: an ended recording is
// pruned only up to its own segment count, a recording still open at most pruneBudget per pass, and every pass shrinks
// the count so the recordings behind it are reached.
func TestPostgresRecordingsPruneArchiveBoundedByInventory(t *testing.T) {
	f := newFixture(t)
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	k1, _ := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	apply := func(kind string, r recording.Report) {
		t.Helper()
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, f.prod, kind, r) }); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	create := func(session string, segments, archived int, end bool, age string) string {
		t.Helper()
		id := "rec_" + uuid.NewString()
		apply(recording.KindStarted, recording.Report{RecordingID: id, TeamID: f.team, SessionID: session, Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now})
		if end {
			apply(recording.KindStopped, recording.Report{RecordingID: id, Reason: recording.ReasonSessionEnded, Bytes: 1, Segments: int64(segments), EndedAt: now})
		}
		if err := f.s.Archived(f.ctx, f.prod, id, archived); err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE paperboat.session_recordings SET started_at = now() - $2::interval WHERE id = $1`, id, age)
		return id
	}
	inflated := create("sess_inflated", 2, 900000, true, "63 days") // ended with 2 segments, claims 900000
	open := create("sess_open", 0, 2500, false, "62 days")          // still open: no inventory, only the pass budget
	behind := create("sess_behind", 3, 3, true, "61 days")
	f.s.cfg.BucketRetentionDays = 60
	bucket := &fakeBucket{prefix: "paperboat"}
	f.s.SetBuckets(bucket)
	f.exec(`INSERT INTO paperboat.team_buckets(team_id,endpoint,region,bucket,prefix,access_key_id,secret,checked_at)
 VALUES($1,'https://s3.example.test','us-east-1','team-bucket','paperboat','AKIAEXAMPLE',decode('00','hex'),now())`, f.team)

	pass := func(wantDeleted int, want map[string]int) {
		t.Helper()
		bucket.deleted = nil
		if err := f.s.PruneArchive(f.ctx); err != nil {
			t.Fatal(err)
		}
		if len(bucket.deleted) != wantDeleted {
			t.Fatalf("pass deleted %d objects, want %d", len(bucket.deleted), wantDeleted)
		}
		for id, n := range want {
			if got := archivedOf(t, f, id); got != n {
				t.Fatalf("archived of %s = %d, want %d", id, got, n)
			}
		}
	}
	// The inflated count is clipped to the 2 real segments and the open recording takes the rest of the budget.
	pass(2+998, map[string]int{inflated: 0, open: 1502, behind: 3})
	pass(1000, map[string]int{open: 502, behind: 3})
	pass(502+3, map[string]int{open: 0, behind: 0})
	if err := f.s.Archived(f.ctx, f.prod, behind, maxArchivedSegments+1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a count past the object key space was accepted: %v", err)
	}
}
