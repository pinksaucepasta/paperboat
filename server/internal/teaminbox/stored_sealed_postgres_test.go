package teaminbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// L12: a stored (team bucket) request never puts a file name, size or hash where the server stores, logs or returns
// it. The sender seals the list; the server keeps the sealed bytes, the count and the total only.
func TestPostgresStoredRequestHoldsNoPlaintextFileMetadata(t *testing.T) {
	f := newStoredFixture(t)
	const name = "l12-secret-plan.pdf"
	sha := strings.Repeat("5e", 32)
	plain, _ := json.Marshal([]File{{Basename: name, Size: 5, SHA256: sha}})
	key := make([]byte, 32)
	nonce := make([]byte, 12)
	rand.Read(key)
	rand.Read(nonce)
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	if _, err := f.s.SetPolicy(f.ctx, f.recipient, Policy{Acceptance: "manual", ReceiptEmail: true}, 1); err != nil {
		t.Fatal(err)
	}

	// A plaintext list for a stored destination is refused and not kept anywhere.
	refused := f.input()
	refused.SealedManifest, refused.FileCount, refused.TotalBytes = nil, 0, 0
	refused.Files = []File{{Basename: name, Size: 5, SHA256: sha}}
	if _, err := f.s.Create(f.ctx, refused); !errors.Is(err, ErrSendModeChanged) {
		t.Fatalf("plaintext files on a stored send: %v, want ErrSendModeChanged", err)
	}

	in := f.input()
	in.SealedManifest = aead.Seal(nonce, nonce, plain, nil)
	r, err := f.s.Create(f.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(in.SealedManifest)
	if !r.Stored || r.Files == nil || len(r.Files) != 0 || r.FileCount != 1 || r.TotalBytes != 5 || !bytes.Equal(r.SealedManifest, in.SealedManifest) || r.ManifestDigest != hex.EncodeToString(digest[:]) {
		t.Fatalf("stored create = %+v", r)
	}
	if retry, err := f.s.Create(f.ctx, in); err != nil || retry.RequestID != r.RequestID {
		t.Fatal("exact retry did not return the same request", err)
	}
	changed := in
	changed.TotalBytes = 6
	if _, err := f.s.Create(f.ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry with another total: %v", err)
	}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, f.metadata()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.StoredUploadURLs(f.ctx, f.sender, r.RequestID, wire.Range{Count: 1}); err != nil {
		t.Fatal(err)
	}
	f.b.objects["stored-tests/v1/files/"+r.RequestID+"/000000.part"] = true
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		t.Fatal(err)
	}

	responses := []any{r}
	for _, account := range []string{f.sender, f.recipient} {
		got, err := f.s.Get(f.ctx, account, r.RequestID)
		if err != nil || len(got.Files) != 0 || got.FileCount != 1 || got.TotalBytes != 5 || got.ManifestDigest != r.ManifestDigest {
			t.Fatalf("get as %s = %+v: %v", account, got, err)
		}
		page, err := f.s.List(f.ctx, account)
		if err != nil || len(page.Requests) != 1 || page.Requests[0].TotalBytes != 5 {
			t.Fatalf("list as %s = %+v: %v", account, page, err)
		}
		responses = append(responses, got, page)
	}
	approved, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.alternate)
	if err != nil {
		t.Fatal(err)
	}
	page, err := f.s.StoredDeliverable(f.ctx, f.alternate)
	if err != nil || len(page.Transfers) != 1 || !bytes.Equal(page.Transfers[0].SealedManifest, in.SealedManifest) || page.Transfers[0].FileCount != 1 || page.Transfers[0].TotalBytes != 5 {
		t.Fatalf("machine delivery = %+v: %v", page, err)
	}
	if _, err := f.s.StoredDownloadURLs(f.ctx, f.alternate, r.RequestID, wire.Range{Count: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredReceived(f.ctx, f.alternate, r.RequestID, r.ManifestDigest); err != nil {
		t.Fatal(err)
	}
	done, err := f.s.Get(f.ctx, f.sender, r.RequestID)
	if err != nil || done.Status != "completed" || done.CommittedBytes != 5 {
		t.Fatalf("stored completion = %+v: %v", done, err)
	}
	// The outbox row is due at the database's now(); the fixture clock is truncated to the second before it.
	f.now = time.Now().UTC().Add(time.Minute)
	sink := &receiptSink{}
	worker, err := NewReceiptWorker(f.s, sink, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.DeliverOne(f.ctx); err != nil || len(sink.calls) != 1 || !strings.Contains(sink.calls[0].Text, "1 file(s)") {
		t.Fatalf("receipt = %+v: %v", sink.calls, err)
	}
	responses = append(responses, approved, page, done, sink.calls)

	for _, v := range responses {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(name)) || bytes.Contains(raw, []byte(sha)) || bytes.Contains(raw, []byte(`"basename"`)) {
			t.Fatalf("a stored response carries plaintext file metadata: %s", raw)
		}
	}
	// Whole rows, as text: the request (including the refused attempt), its activity and its receipt.
	for _, table := range []string{"team_inbox_requests", "audit_events", "team_inbox_receipt_outbox"} {
		var leaked int
		if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.`+table+` x WHERE x::text LIKE '%'||$1||'%' OR x::text LIKE '%'||$2||'%'`, name, sha).Scan(&leaked); err != nil || leaked != 0 {
			t.Fatalf("%s rows holding the plaintext name or hash: %d (%v)", table, leaked, err)
		}
	}
	var manifest []byte
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT manifest FROM paperboat.team_inbox_requests WHERE request_id=$1`, r.RequestID).Scan(&manifest); err != nil || manifest != nil {
		t.Fatalf("stored row kept a plaintext manifest: %q (%v)", manifest, err)
	}
}

func TestPostgresStoredCreateRefusesBadSealedInput(t *testing.T) {
	f := newStoredFixture(t)
	for name, tc := range map[string]struct {
		edit func(*RequestInput)
		want error
	}{
		"plaintext files": {func(in *RequestInput) {
			in.SealedManifest = nil
			in.Files = []File{{Basename: "x", SHA256: strings.Repeat("a", 64)}}
		}, ErrSendModeChanged},
		"files and sealed":   {func(in *RequestInput) { in.Files = []File{{Basename: "x", SHA256: strings.Repeat("a", 64)}} }, ErrInvalid},
		"oversize sealed":    {func(in *RequestInput) { in.SealedManifest = make([]byte, wire.MaxSealedManifestBytes+1) }, ErrInvalid},
		"sealed without tag": {func(in *RequestInput) { in.SealedManifest = make([]byte, 28) }, ErrInvalid},
		"no files":           {func(in *RequestInput) { in.FileCount = 0 }, ErrInvalid},
		"too many files":     {func(in *RequestInput) { in.FileCount = wire.MaxFiles + 1 }, ErrInvalid},
		"negative total":     {func(in *RequestInput) { in.TotalBytes = -1 }, ErrInvalid},
	} {
		in := f.input()
		tc.edit(&in)
		if _, err := f.s.Create(f.ctx, in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	var limit *ManifestLimitError
	in := f.input()
	in.FileCount = wire.MaxFiles + 1
	if _, err := f.s.Create(f.ctx, in); !errors.As(err, &limit) || limit.MaxBatchFiles != wire.MaxFiles {
		t.Errorf("too many files: %v, want the %d-file limit", err, wire.MaxFiles)
	}
	f.s.SetBuckets(nil)
	if _, err := f.s.Create(f.ctx, f.input()); !errors.Is(err, ErrSendModeChanged) {
		t.Errorf("sealed list on a live send: %v, want ErrSendModeChanged", err)
	}
	own := f.input()
	own.DestinationMachineID = f.source
	if _, err := f.s.Create(f.ctx, own); !errors.Is(err, ErrSendModeChanged) {
		t.Errorf("sealed list to the sender's own machine: %v, want ErrSendModeChanged", err)
	}
	var rows int
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.team_inbox_requests WHERE sender_account=$1`, f.sender).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("refused sends left %d rows (%v)", rows, err)
	}
}

func TestPostgresStoredSendModeMatchesCreate(t *testing.T) {
	f := newStoredFixture(t)
	if stored, err := f.s.SendMode(f.ctx, f.sender, f.source, f.destination); err != nil || !stored {
		t.Fatalf("bucket files on: stored=%v %v", stored, err)
	}
	if stored, err := f.s.SendMode(f.ctx, f.sender, f.source, f.source); err != nil || stored {
		t.Fatalf("own machine: stored=%v %v, want live", stored, err)
	}
	if _, err := f.s.SendMode(f.ctx, f.recipient, f.source, f.destination); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another account's source: %v, want ErrForbidden", err)
	}
	f.b.enabled = false
	if stored, err := f.s.SendMode(f.ctx, f.sender, f.source, f.destination); err != nil || stored {
		t.Fatalf("bucket files off: stored=%v %v, want live", stored, err)
	}
}
