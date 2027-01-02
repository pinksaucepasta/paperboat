package recordings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage/filestoragetest"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// A recording is not found in another storage, opens again after changing back, and one that was half copied is copied anew.
func TestPostgresRecordingsAfterAStorageChange(t *testing.T) {
	f := newFixture(t)
	files, s3 := filestoragetest.New(t, f.store)
	admin := "opr_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,$1||'@example.test','x')`, admin)
	change := func(place string, leave bool) error {
		in := filestoragetest.Place(place)
		in.LeaveFiles = leave
		_, err := files.Save(f.ctx, admin, in)
		return err
	}
	if err := change("one", false); err != nil {
		t.Fatal(err)
	}
	buckets := teambucket.New(f.store, "test-bucket-custody-key")
	buckets.WithoutPlans(files.Storage)
	f.s.SetBuckets(buckets)

	machine := "mst_" + f.member
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'own','linux','amd64','/w','online','occupied',true)`, machine, f.member)
	scope := recording.PersonalScope(f.member)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.session_recordings WHERE team_id=$1`, `DELETE FROM paperboat.recording_key_grants WHERE team_id=$1`,
			`DELETE FROM paperboat.recording_keys WHERE team_id=$1`, `DELETE FROM paperboat.user_machines WHERE user_id=substr($1, 10)`} {
			_, _ = f.store.SQL().ExecContext(context.Background(), q, scope)
		}
	})
	key, _ := newKey(t, scope, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.member, personalWorkspace, recording.KeyCreate{Key: key, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	record := func(segments int64) string {
		id := "rec_" + uuid.NewString()
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := ApplyReportTx(ctx, tx, machine, recording.KindStarted, recording.Report{RecordingID: id, TeamID: scope, SessionID: "sess_" + id, Trigger: recording.TriggerRule, KeyGeneration: 1, Accounts: []string{f.member}, StartedAt: now}); err != nil {
				return err
			}
			return ApplyReportTx(ctx, tx, machine, recording.KindStopped, recording.Report{RecordingID: id, Reason: recording.ReasonSessionEnded, Bytes: 4096, Segments: segments, EndedAt: now})
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	body := func(id string, index int) []byte { return []byte(id + string(rune('0'+index))) }
	upload := func(id string, index int) error {
		sum := sha256.Sum256(body(id, index))
		urls, err := f.s.UploadURLs(f.ctx, machine, id, shared.UploadRequest{Segments: []shared.Segment{{Index: index, Bytes: int64(len(body(id, index))), SHA256: hex.EncodeToString(sum[:])}}})
		if err != nil {
			return err
		}
		if status, answer := s3.Do(t, http.MethodPut, urls.Uploads[0], body(id, index)); status != http.StatusOK {
			t.Fatalf("upload = %d %s", status, answer)
		}
		return nil
	}
	opens := func(id string, index int) bool {
		out, err := f.s.Replay(f.ctx, f.member, id, recording.ReplayRequest{Source: recording.SourceBucket})
		if err != nil {
			t.Fatal(err)
		}
		status, answer := s3.Do(t, http.MethodGet, out.Segments[index], nil)
		if status != http.StatusNotFound && (status != http.StatusOK || answer != string(body(id, index))) {
			t.Fatalf("segment %d = %d %s", index, status, answer)
		}
		return status == http.StatusOK
	}

	whole, half := record(1), record(2)
	for _, err := range []error{upload(whole, 0), f.s.Archived(f.ctx, machine, whole, 1), upload(half, 0), f.s.Archived(f.ctx, machine, half, 1), upload(half, 1)} {
		if err != nil {
			t.Fatal(err)
		}
	}

	var left *filestorage.LeftError
	if err := change("two", false); !errors.As(err, &left) || left.Recordings < 2 || !opens(whole, 0) {
		t.Fatalf("a change that leaves recordings = %v", err)
	}
	s3.Refuse(http.MethodPut)
	var probe *teambucket.ProbeError
	if err := change("two", true); !errors.As(err, &probe) || probe.Step != "write" || !opens(whole, 0) {
		t.Fatalf("a storage that takes nothing = %v", err)
	}
	s3.Refuse("")
	if err := change("two", true); err != nil {
		t.Fatal(err)
	}
	if opens(whole, 0) || archivedOf(t, f, whole) != 1 {
		t.Fatal("a recording of the old storage is found in the new one, or marked as gone")
	}
	if _, err := f.s.Replay(f.ctx, f.member, half, recording.ReplayRequest{Source: recording.SourceBucket}); !errors.Is(err, ErrNotArchived) {
		t.Fatalf("a recording that is copied anew is looked for in the new storage: %v", err)
	}
	// What was uploaded to the old storage does not count in the new one, and nothing joins it there.
	if err := f.s.Archived(f.ctx, machine, half, 2); !errors.Is(err, ErrRestart) {
		t.Fatalf("the old storage's upload counts: %v", err)
	}
	if err := upload(half, 1); !errors.Is(err, ErrRestart) {
		t.Fatalf("the second half goes to the new storage: %v", err)
	}
	for _, err := range []error{upload(half, 0), upload(half, 1), f.s.Archived(f.ctx, machine, half, 2)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if !opens(half, 0) || !opens(half, 1) {
		t.Fatal("the recording copied anew does not open")
	}

	// A deletion that waits is told, and carried out in the old storage only when the change goes on.
	held := s3.Objects()
	f.exec(`DELETE FROM paperboat.session_recordings WHERE id=$1`, half)
	if err := change("one", false); !errors.As(err, &left) || left.Recordings < 1 || left.Deletions != 1 || s3.Objects() != held {
		t.Fatalf("a refused change = %v, %d objects of %d", err, s3.Objects(), held)
	}
	if err := change("one", true); err != nil || s3.Objects() != held-2 {
		t.Fatalf("a deletion that waits = %v, %d objects of %d", err, s3.Objects(), held)
	}
	if !opens(whole, 0) {
		t.Fatal("after changing back the recording does not open")
	}
	// The same place with another key asks nothing.
	in := filestoragetest.Place("one")
	in.SecretKey = "another-key"
	if _, err := files.Save(f.ctx, admin, in); err != nil || !opens(whole, 0) {
		t.Fatalf("another key = %v", err)
	}
	// Only a deletion is left and the old storage refuses it: it was tried, and the admin is told so.
	held = s3.Objects()
	f.exec(`DELETE FROM paperboat.session_recordings WHERE id=$1`, whole)
	s3.Refuse("LIST")
	if err := change("two", false); !errors.As(err, &left) || *left != (filestorage.LeftError{Deletions: 1}) || s3.Objects() != held {
		t.Fatalf("a deletion that cannot be carried out = %v", err)
	}
	s3.Refuse("")
	if err := change("two", false); err != nil || s3.Objects() >= held {
		t.Fatalf("a deletion that can = %v, %d objects of %d", err, s3.Objects(), held)
	}
}

// The storage another machine of the installation runs is at the address the settings give now; an outside one keeps its own.
func TestPostgresTheStorageOfAMachineFollowsItsName(t *testing.T) {
	f := newFixture(t)
	files, _ := filestoragetest.New(t, f.store)
	at := func(want string) {
		t.Helper()
		if place, err := files.Storage.Current(f.ctx, f.store.Pool()); err != nil || place == nil || place.Endpoint != want {
			t.Fatalf("the files are at %+v (%v), want %s", place, err, want)
		}
	}
	files.Storage.MachineEndpoint = "https://one.example.test"
	keys := installation.StorageKeys{Region: "test-region", Bucket: "files", AccessKey: "test-access", SecretKey: "test-one"}
	if err := files.UseMachine(f.ctx, "", keys, func(context.Context, *db.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	files.Storage.MachineEndpoint = "https://two.example.test"
	at("https://two.example.test")
	again := filestoragetest.Place("two") // an admin enters another key for it
	again.LeaveFiles = true
	if _, err := files.Save(f.ctx, "", again); err != nil {
		t.Fatal(err)
	}
	files.Storage.MachineEndpoint = "https://three.example.test"
	at("https://three.example.test")
	outside := filestoragetest.Place("outside")
	outside.LeaveFiles = true
	if _, err := files.Save(f.ctx, "", outside); err != nil {
		t.Fatal(err)
	}
	at("https://outside.example.test")
}
