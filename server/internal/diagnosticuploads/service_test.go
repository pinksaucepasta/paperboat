package diagnosticuploads

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

type memoryRepository struct{ intent Intent }

func (r *memoryRepository) Reserve(_ context.Context, _ CreateRequest, hash [32]byte, proposed Intent, _ DailyByteLimits) (Intent, error) {
	if r.intent.ID != "" {
		if r.intent.RequestHash != hash {
			return Intent{}, ErrIdempotencyConflict
		}
		return r.intent, nil
	}
	r.intent = proposed
	return proposed, nil
}
func (r *memoryRepository) Get(_ context.Context, userID, intentID string) (Intent, error) {
	if r.intent.UserID != userID || r.intent.ID != intentID {
		return Intent{}, ErrNotFound
	}
	return r.intent, nil
}
func (r *memoryRepository) Find(_ context.Context, userID, reference string) (Intent, error) {
	if userID != "" && r.intent.UserID != userID || r.intent.CorrelationID != reference {
		return Intent{}, ErrNotFound
	}
	return r.intent, nil
}

func (r *memoryRepository) Complete(_ context.Context, userID, intentID string, metadata ObjectMetadata, now time.Time) (Intent, error) {
	if r.intent.UserID != userID || r.intent.ID != intentID {
		return Intent{}, ErrNotFound
	}
	if r.intent.State == "uploaded" {
		return r.intent, nil
	}
	r.intent.State, r.intent.UploadedAt, r.intent.ObjectETag = "uploaded", now, metadata.ETag
	return r.intent, nil
}

type memoryObjects struct {
	metadata  ObjectMetadata
	statErr   error
	deleteErr error
	deleted   []string
}

func (m *memoryObjects) AuthorizePut(_ context.Context, _ string, _ int64, _ [32]byte, _ time.Time) (UploadAuthority, error) {
	return UploadAuthority{URL: "https://objects.example/upload", Headers: map[string]string{"x-checksum-sha256": "bound"}}, nil
}
func (m *memoryObjects) Stat(_ context.Context, _ string) (ObjectMetadata, error) {
	return m.metadata, m.statErr
}
func (m *memoryObjects) AuthorizeGet(_ context.Context, key, fileName string, _ time.Duration) (string, error) {
	return "https://objects.example/" + key + "?name=" + fileName, nil
}
func (m *memoryObjects) Delete(_ context.Context, key string) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	m.deleted = append(m.deleted, key)
	return nil
}

type cleanupRepository struct {
	items   []CleanupItem
	expired []string
	deleted []string
}

func (r *cleanupRepository) Reserve(context.Context, CreateRequest, [32]byte, Intent, DailyByteLimits) (Intent, error) {
	return Intent{}, ErrInvalid
}
func (r *cleanupRepository) Get(context.Context, string, string) (Intent, error) {
	return Intent{}, ErrInvalid
}
func (r *cleanupRepository) Find(context.Context, string, string) (Intent, error) {
	return Intent{}, ErrNotFound
}

func (r *cleanupRepository) Complete(context.Context, string, string, ObjectMetadata, time.Time) (Intent, error) {
	return Intent{}, ErrInvalid
}
func (r *cleanupRepository) CleanupCandidates(context.Context, time.Time, int) ([]CleanupItem, error) {
	return append([]CleanupItem(nil), r.items...), nil
}
func (r *cleanupRepository) MarkExpired(_ context.Context, id string, _ time.Time) error {
	r.expired = append(r.expired, id)
	return nil
}
func (r *cleanupRepository) DeleteRetained(_ context.Context, id string, _ time.Time) error {
	r.deleted = append(r.deleted, id)
	return nil
}

func TestCreateAndCompleteExactUpload(t *testing.T) {
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	repository := &memoryRepository{}
	objects := &memoryObjects{}
	service, err := New(repository, objects)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now }
	service.random = deterministicRandom()
	request := validRequest()
	intent, authority, err := service.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if authority.URL == "" || intent.ExpiresAt.Sub(now) != IntentLifetime || intent.Bytes != request.Bytes {
		t.Fatalf("unexpected intent: %#v %#v", intent, authority)
	}
	objects.metadata = ObjectMetadata{Bytes: intent.Bytes, SHA256: intent.SHA256, ETag: "etag-1"}
	completed, err := service.Complete(context.Background(), request.UserID, intent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != "uploaded" || completed.CorrelationID != request.CorrelationID {
		t.Fatalf("unexpected completion: %#v", completed)
	}
	objects.statErr = errors.New("must not stat completed replay")
	replayed, err := service.Complete(context.Background(), request.UserID, intent.ID)
	if err != nil || replayed.ObjectETag != "etag-1" {
		t.Fatalf("completion replay: %#v %v", replayed, err)
	}
}

func TestCreateIdempotencyReplayAndConflict(t *testing.T) {
	repository := &memoryRepository{}
	service, _ := New(repository, &memoryObjects{})
	service.random = deterministicRandom()
	request := validRequest()
	first, _, err := service.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := service.Create(context.Background(), request)
	if err != nil || first.ID != second.ID || first.ObjectKey != second.ObjectKey {
		t.Fatalf("replay changed intent: %#v %#v %v", first, second, err)
	}
	request.Bytes++
	if _, _, err := service.Create(context.Background(), request); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict error = %v", err)
	}
}

func TestCompleteRejectsMismatchAndExpiry(t *testing.T) {
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	repository := &memoryRepository{}
	objects := &memoryObjects{}
	service, _ := New(repository, objects)
	service.clock = func() time.Time { return now }
	service.random = deterministicRandom()
	intent, _, err := service.Create(context.Background(), validRequest())
	if err != nil {
		t.Fatal(err)
	}
	objects.metadata = ObjectMetadata{Bytes: intent.Bytes + 1, SHA256: intent.SHA256, ETag: "etag"}
	if _, err := service.Complete(context.Background(), intent.UserID, intent.ID); !errors.Is(err, ErrUploadMismatch) {
		t.Fatalf("length mismatch = %v", err)
	}
	objects.metadata.Bytes, objects.metadata.SHA256[0] = intent.Bytes, intent.SHA256[0]^0xff
	if _, err := service.Complete(context.Background(), intent.UserID, intent.ID); !errors.Is(err, ErrUploadMismatch) {
		t.Fatalf("hash mismatch = %v", err)
	}
	service.clock = func() time.Time { return intent.ExpiresAt }
	if _, err := service.Complete(context.Background(), intent.UserID, intent.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("expiry = %v", err)
	}
}

func TestCreateRejectsInvalidCategoriesAndSize(t *testing.T) {
	service, _ := New(&memoryRepository{}, &memoryObjects{})
	request := validRequest()
	request.Categories[0] = "paths"
	if _, _, err := service.Create(context.Background(), request); !errors.Is(err, ErrInvalid) {
		t.Fatalf("categories = %v", err)
	}
	request = validRequest()
	request.Bytes = MaximumBundleBytes + 1
	if _, _, err := service.Create(context.Background(), request); !errors.Is(err, ErrInvalid) {
		t.Fatalf("size = %v", err)
	}
}

func TestCleanupDeletesObjectsBeforeChangingAuthority(t *testing.T) {
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	repository := &cleanupRepository{items: []CleanupItem{
		{ID: "pending", ObjectKey: "diagnostics/diag_0123456789abcdef/0123456789abcdef.zip", State: "pending", ExpiresAt: now, RetainUntil: now.Add(time.Hour)},
		{ID: "retained", ObjectKey: "diagnostics/diag_fedcba9876543210/fedcba9876543210.zip", State: "uploaded", ExpiresAt: now.Add(-time.Hour), RetainUntil: now},
	}}
	objects := &memoryObjects{}
	service, _ := New(repository, objects)
	service.clock = func() time.Time { return now }
	if err := service.Cleanup(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repository.expired, []string{"pending"}) || !slices.Equal(repository.deleted, []string{"retained"}) || len(objects.deleted) != 2 {
		t.Fatalf("expired=%v metadata deleted=%v objects=%v", repository.expired, repository.deleted, objects.deleted)
	}
	repository.expired, repository.deleted = nil, nil
	objects.deleteErr = errors.New("storage down")
	if err := service.Cleanup(context.Background(), 100); err == nil || len(repository.expired) != 0 || len(repository.deleted) != 0 {
		t.Fatalf("failure changed metadata: expired=%v deleted=%v error=%v", repository.expired, repository.deleted, err)
	}
}

func TestCleanupWorkerPreservesStorageFailureWhenCanceled(t *testing.T) {
	repository := &cleanupRepository{items: []CleanupItem{{ID: "pending", ObjectKey: "diagnostics/diagnostic_01234567-89ab-4def-8123-456789abcdef/01234567-89ab-4def-8123-456789abcdef.zip", State: "pending"}}}
	objects := &memoryObjects{deleteErr: errors.Join(syscall.EIO, context.Canceled)}
	service, err := New(repository, objects)
	if err != nil {
		t.Fatal(err)
	}

	progress := workers.NewProgress(time.Minute)
	progress.Register("worker_diagnostic_uploads")
	var got workers.IterationFault
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	workerCtx := progress.Context(ctx, "worker_diagnostic_uploads", func(_ context.Context, fault workers.IterationFault, _ bool) { got = fault })
	err = service.Worker(time.Minute)(workerCtx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("worker exit cause = %v, want context cancellation", err)
	}
	if got.Code != "diagnostic_cleanup_failed" || !errors.Is(got.Err, syscall.EIO) || !errors.Is(got.Err, context.Canceled) {
		t.Fatalf("cleanup failure was dropped or rewritten during shutdown: %+v", got)
	}
	if len(repository.expired) != 0 || len(repository.deleted) != 0 || len(objects.deleted) != 0 {
		t.Fatalf("failed cleanup changed authority/storage state: expired=%v metadata=%v objects=%v", repository.expired, repository.deleted, objects.deleted)
	}
}

func validRequest() CreateRequest {
	return CreateRequest{UserID: "usr_test", CLIClientSessionID: "cli_test", OperationKey: "operation-key-0001",
		CorrelationID: "support_01234567-89ab-4def-8123-456789abcdef", Bytes: 1024,
		SHA256:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Categories: []string{"manifest", "recent_events", "redacted_events", "status"}}
}

func deterministicRandom() func([]byte) error {
	var value byte
	return func(buffer []byte) error {
		for index := range buffer {
			value++
			buffer[index] = value
		}
		return nil
	}
}

// The failure references a client lists are validated (at most 64, each a valid reference), deduplicated,
// exclude the upload's own reference, and are part of the idempotent request.
func TestCreateRequestFailureReferences(t *testing.T) {
	request := validRequest()
	other := "support_11111111-2222-4333-8444-555555555555"
	request.FailureReferences = []string{other, request.CorrelationID, " " + other + " "}
	normalized, digest, err := normalizeRequest(request)
	if err != nil || len(normalized.FailureReferences) != 1 || normalized.FailureReferences[0] != other {
		t.Fatalf("normalized %q err %v", normalized.FailureReferences, err)
	}
	request.FailureReferences = nil
	if _, without, _ := normalizeRequest(request); without == digest {
		t.Fatal("failure references are not part of the idempotent request")
	}
	request.FailureReferences = []string{"free text"}
	if _, _, err := normalizeRequest(request); err == nil {
		t.Fatal("an invalid failure reference was accepted")
	}
	request.FailureReferences = make([]string, MaximumFailureReferences+1)
	for i := range request.FailureReferences {
		request.FailureReferences[i] = other
	}
	if _, _, err := normalizeRequest(request); err == nil {
		t.Fatal("more than MaximumFailureReferences were accepted")
	}
}

// CheckDailyLimits refuses the intent that would cross a machine's or an account's bytes of the window, says when
// enough of the earliest charges leave the window, and leaves other machines alone.
func TestCheckDailyLimits(t *testing.T) {
	const mib = 1 << 20
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	limits := DailyByteLimits{Machine: 100 * mib, Account: 150 * mib}
	charges := []Charge{
		{CLIClientSessionID: "cli_a", CreatedAt: now.Add(-20 * time.Hour), Bytes: 25 * mib},
		{CLIClientSessionID: "cli_b", CreatedAt: now.Add(-10 * time.Hour), Bytes: 25 * mib},
		{CLIClientSessionID: "cli_a", CreatedAt: now.Add(-5 * time.Hour), Bytes: 25 * mib},
		{CLIClientSessionID: "cli_a", CreatedAt: now.Add(-1 * time.Hour), Bytes: 25 * mib},
	}
	intent := func(session string, bytes int64) Intent {
		return Intent{CLIClientSessionID: session, Bytes: bytes, CreatedAt: now}
	}
	wait := func(err error) time.Duration {
		var limited *LimitError
		if !errors.As(err, &limited) {
			t.Fatalf("error %v, want a LimitError", err)
		}
		return limited.RetryAfter
	}
	// Machine a has 75 MiB: 25 more fit, 25 MiB + 1 byte does not until its oldest charge leaves (4 h).
	if err := CheckDailyLimits(charges, intent("cli_a", 25*mib), limits); err != nil {
		t.Fatalf("up to the machine limit: %v", err)
	}
	if got := wait(CheckDailyLimits(charges, intent("cli_a", 25*mib+1), limits)); got != 4*time.Hour {
		t.Fatalf("past the machine limit: retry after %v, want 4h", got)
	}
	// Machine b has 25 MiB of its 100, but the account has 100 of 150: 50 MiB fit, 50 MiB + 1 byte waits for the
	// account's oldest charge (machine a's) to leave.
	if err := CheckDailyLimits(charges, intent("cli_b", 50*mib), limits); err != nil {
		t.Fatalf("another machine under both limits: %v", err)
	}
	if got := wait(CheckDailyLimits(charges, intent("cli_b", 50*mib+1), limits)); got != 4*time.Hour {
		t.Fatalf("past the account limit across machines: retry after %v, want 4h", got)
	}
	// Freeing machine a's 26th MiB needs its two oldest charges gone; the account needs only its oldest.
	if got := wait(CheckDailyLimits(charges, intent("cli_a", 50*mib+1), limits)); got != 19*time.Hour {
		t.Fatalf("two charges to free: retry after %v, want 19h", got)
	}
	if got := wait(CheckDailyLimits(nil, intent("cli_c", 101*mib), limits)); got != DailyWindow {
		t.Fatalf("a bundle larger than the limit: retry after %v, want %v", got, DailyWindow)
	}
	if err := CheckDailyLimits(charges, intent("cli_a", 25*mib+1), DailyByteLimits{}); err != nil {
		t.Fatalf("no limits configured: %v", err)
	}
}

func TestDailyByteLimitBounds(t *testing.T) {
	service, err := New(&memoryRepository{}, &memoryObjects{})
	if err != nil {
		t.Fatal(err)
	}
	if service.SetDailyByteLimits(DailyByteLimits{Machine: MaximumBundleBytes - 1, Account: MaximumBundleBytes}) == nil ||
		service.SetDailyByteLimits(DailyByteLimits{Machine: MaximumBundleBytes, Account: 0}) == nil {
		t.Fatal("a daily limit smaller than one bundle was accepted")
	}
	if err := service.SetDailyByteLimits(DailyByteLimits{Machine: MaximumBundleBytes, Account: MaximumBundleBytes}); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadNamesWhyThereIsNone(t *testing.T) {
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	repository, objects := &memoryRepository{}, &memoryObjects{}
	service, err := New(repository, objects)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now }
	request := validRequest()
	if _, _, err := service.Create(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	download := func(reference string, want error) {
		t.Helper()
		if _, link, err := service.Download(t.Context(), reference); !errors.Is(err, want) || (link == "") != (want != nil) {
			t.Fatalf("link %q, error %v, want %v", link, err, want)
		}
	}
	download(request.CorrelationID, ErrNotFound) // never finished
	repository.intent.State = "uploaded"
	download(request.CorrelationID, nil)
	download("support_fedcba98-7654-4210-8edc-ba9876543210", ErrNotFound)
	download("not a reference", ErrInvalid)
	objects.statErr = ErrNotFound
	download(request.CorrelationID, ErrFileMissing)
	objects.statErr = syscall.ECONNREFUSED
	download(request.CorrelationID, ErrUnavailable)
	objects.statErr = nil
	now = now.Add(Retention)
	download(request.CorrelationID, ErrNotFound)
}

// Every text that says how long a bundle is kept says Retention.
func TestTextsSayTheRetention(t *testing.T) {
	days := fmt.Sprint(int(Retention.Hours() / 24))
	for file, want := range map[string]string{
		"marketing/src/pages/legal/privacy.astro":       "Bug report bundles: " + days + " days.",
		"marketing/src/pages/docs.astro":                "deletes an uploaded bundle after " + days + " days",
		"cli/cmd/pb/help_text_core.go":                  "deletes an uploaded bundle after " + days + " days",
		"server/docs/openapi.json":                      "deletes a bundle " + days + " days after",
		"admin/app/(panel)/errors/[reference]/page.tsx": "diagnostic bundles for " + days + ".",
	} {
		text, err := os.ReadFile("../../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), want) {
			t.Errorf("%s does not say %q", file, want)
		}
	}
}
