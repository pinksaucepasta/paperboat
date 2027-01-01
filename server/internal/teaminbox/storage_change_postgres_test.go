package teaminbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage/filestoragetest"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// A waiting file is not found in another storage and still waits, opens again after changing back, and an upload that a change cut
// starts again instead of being half in both.
func TestPostgresWaitingFilesAfterAStorageChange(t *testing.T) {
	f := newStoredFixture(t)
	files, s3 := filestoragetest.New(t, f.db)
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
	buckets := teambucket.New(f.db, "test-bucket-custody-key")
	buckets.WithoutPlans(files.Storage)
	f.s.SetBuckets(buckets)

	first, second := bytes.Repeat([]byte{4}, 30), bytes.Repeat([]byte{5}, 31) // 2 and 3 bytes sealed
	send := func() string {
		t.Helper()
		in := f.input()
		in.FileCount = 2
		r, err := f.s.Create(f.ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		m := f.metadata()
		sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
		m.Parts = []wire.Part{{Index: 0, File: 0, Bytes: 30, SHA256: sum(first)}, {Index: 1, File: 1, Bytes: 31, SHA256: sum(second)}}
		if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, m); err != nil {
			t.Fatal(err)
		}
		return r.RequestID
	}
	put := func(id string, part int) error {
		urls, err := f.s.StoredUploadURLs(f.ctx, f.sender, id, wire.Range{First: part, Count: 1})
		if err != nil {
			return err
		}
		if status, answer := s3.Do(t, http.MethodPut, urls.URLs[0], [][]byte{first, second}[part]); status != http.StatusOK {
			t.Fatalf("upload = %d %s", status, answer)
		}
		return nil
	}
	opens := func(id string) bool {
		t.Helper()
		urls, err := f.s.StoredDownloadURLs(f.ctx, f.destination, id, wire.Range{First: 0, Count: 2})
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, u := range urls.URLs {
			if status, _ := s3.Do(t, http.MethodGet, u, nil); status == http.StatusOK {
				found++
			} else if status != http.StatusNotFound {
				t.Fatalf("download = %d", status)
			}
		}
		if found == 1 {
			t.Fatal("the files are half in one storage")
		}
		return found == 2
	}

	accept := func(id string) error {
		r, err := f.s.Get(f.ctx, f.recipient, id)
		if err == nil {
			_, err = f.s.Decide(f.ctx, f.recipient, id, "approved", r.DecisionGeneration, f.destination)
		}
		return err
	}

	waiting, cut, taken := send(), send(), send()
	for _, err := range []error{put(waiting, 0), put(waiting, 1), f.s.StoredUploaded(f.ctx, f.sender, waiting), accept(waiting), put(cut, 0),
		put(taken, 0), put(taken, 1), f.s.StoredUploaded(f.ctx, f.sender, taken)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// Taken back while the storage deletes nothing: that waits, a refused change leaves it alone, and it is done before the change.
	s3.Refuse(http.MethodDelete)
	_, _ = f.s.CancelStored(f.ctx, f.sender, taken)
	s3.Refuse("")
	held := s3.Objects()
	var left *filestorage.LeftError
	if err := change("two", false); !errors.As(err, &left) || left.Files != 2 || left.Deletions != 1 || s3.Objects() != held || !opens(waiting) {
		t.Fatalf("a change that leaves files = %v", err)
	}
	if err := change("two", true); err != nil || s3.Objects() != held-2 {
		t.Fatalf("the change = %v, %d objects of %d", err, s3.Objects(), held)
	}
	if opens(waiting) {
		t.Fatal("a file of the old storage is found in the new one")
	}
	if err := f.s.PruneStored(f.ctx); err != nil {
		t.Fatal(err)
	}
	if page, err := f.s.StoredDeliverable(f.ctx, f.destination); err != nil || len(page.Transfers) != 1 || page.Transfers[0].RequestID != waiting {
		t.Fatalf("the file no longer waits: %+v %v", page, err)
	}
	if err := put(cut, 1); !errors.Is(err, ErrRestart) {
		t.Fatalf("the second part goes to the new storage: %v", err)
	}
	if err := f.s.StoredUploaded(f.ctx, f.sender, cut); !errors.Is(err, ErrRestart) {
		t.Fatalf("the cut upload counts: %v", err)
	}
	for _, err := range []error{put(cut, 0), put(cut, 1), f.s.StoredUploaded(f.ctx, f.sender, cut), accept(cut)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if !opens(cut) {
		t.Fatal("the files uploaded anew do not open")
	}
	if err := change("one", true); err != nil {
		t.Fatal(err)
	}
	if !opens(waiting) {
		t.Fatal("after changing back the files do not open")
	}
}

// A storage that does not answer when the server starts lets the console's pages in once it does.
func TestPostgresBrowsersAreAllowedOnceTheStorageAnswers(t *testing.T) {
	f := newStoredFixture(t)
	files, s3 := filestoragetest.New(t, f.db)
	admin := "opr_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES($1,$1||'@example.test','x')`, admin)
	if _, err := files.Save(f.ctx, admin, filestoragetest.Place("one")); err != nil {
		t.Fatal(err)
	}
	s3.Refuse(http.MethodGet)
	if err := files.AllowBrowsers(f.ctx); err == nil {
		t.Fatal("a storage that refuses counts as done")
	}
	s3.Refuse("")
	if err := files.AllowBrowsers(f.ctx); err != nil {
		t.Fatal(err)
	}
}
