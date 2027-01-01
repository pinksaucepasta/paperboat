package diagnosticuploads

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type integrationObjects struct {
	mu       sync.Mutex
	metadata map[string]ObjectMetadata
	deleted  []string
}

func (s *integrationObjects) AuthorizePut(_ context.Context, key string, _ int64, _ [32]byte, _ time.Time) (UploadAuthority, error) {
	return UploadAuthority{URL: "https://objects.example.test/" + key, Headers: map[string]string{"If-None-Match": "*"}}, nil
}
func (s *integrationObjects) Stat(_ context.Context, key string) (ObjectMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	metadata, ok := s.metadata[key]
	if !ok {
		return ObjectMetadata{}, ErrNotFound
	}
	return metadata, nil
}
func (s *integrationObjects) AuthorizeGet(_ context.Context, key, _ string, _ time.Duration) (string, error) {
	return "https://objects.example.test/" + key, nil
}
func (s *integrationObjects) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.metadata, key)
	s.deleted = append(s.deleted, key)
	return nil
}

func TestSQLRepositoryDiagnosticUploadLifecycle(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run diagnostic upload repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := strings.ToLower(strings.ReplaceAll(t.Name(), "/", "_")) + fmt.Sprint(time.Now().UnixNano())
	userA, userB := "diag_user_a_"+suffix, "diag_user_b_"+suffix
	clientA, clientB := "diag_cli_a_"+suffix, "diag_cli_b_"+suffix
	for _, userID := range []string{userA, userB} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []struct{ id, user string }{{clientA, userA}, {clientB, userB}} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions (id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES ($1,$2,$3,'Diagnostics test','desktop','test',ARRAY['diagnostics:upload'],'active',$4,$4)`, value.id, value.user, "client_"+value.id, now); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	objects := &integrationObjects{metadata: make(map[string]ObjectMetadata)}
	service, err := New(repository, objects)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now }
	request := validRequest()
	request.UserID, request.CLIClientSessionID, request.OperationKey = userA, clientA, "diagnostic-operation-"+suffix
	// The reference a client-only failure (an install) printed before the user ran `pb bugreport`.
	clientFailure := supportreport.NewReference()
	request.FailureReferences = []string{clientFailure}
	intent, _, err := service.Create(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	replay, _, err := service.Create(ctx, request)
	if err != nil || replay.ID != intent.ID || replay.ObjectKey != intent.ObjectKey {
		t.Fatalf("replay=%#v error=%v", replay, err)
	}
	conflict := request
	conflict.Bytes++
	if _, _, err := service.Create(ctx, conflict); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("conflict=%v", err)
	}
	if _, err := service.Complete(ctx, userB, intent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user completion=%v", err)
	}
	uploaded := func(userID, reference string) (string, error) {
		found, err := service.Find(ctx, userID, reference)
		if errors.Is(err, ErrNotFound) || err == nil && found.State != "uploaded" {
			return "", nil
		}
		return found.UserID, err
	}
	if found, err := uploaded(userA, request.CorrelationID); err != nil || found != "" {
		t.Fatalf("a pending upload resolved as uploaded: %v %v", found, err)
	}
	if found, err := uploaded(userA, clientFailure); err != nil || found != "" {
		t.Fatalf("a pending upload resolved its failure reference: %v %v", found, err)
	}
	objects.metadata[intent.ObjectKey] = ObjectMetadata{Bytes: intent.Bytes, SHA256: intent.SHA256, ETag: "etag-integration"}
	const workers = 8
	errorsByWorker := make(chan error, workers)
	var wait sync.WaitGroup
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			completed, completeErr := service.Complete(ctx, userA, intent.ID)
			if completeErr == nil && (completed.State != "uploaded" || completed.CorrelationID != request.CorrelationID) {
				completeErr = fmt.Errorf("invalid completion: %#v", completed)
			}
			errorsByWorker <- completeErr
		}()
	}
	wait.Wait()
	close(errorsByWorker)
	for err := range errorsByWorker {
		if err != nil {
			t.Fatal(err)
		}
	}
	if found, err := uploaded("", request.CorrelationID); err != nil || found != userA {
		t.Fatalf("an operator does not learn who uploaded it: %q %v", found, err)
	}
	if found, err := uploaded(userA, request.CorrelationID); err != nil || found != userA {
		t.Fatalf("the uploader's reference does not resolve: %v %v", found, err)
	}
	if found, err := uploaded(userB, request.CorrelationID); err != nil || found != "" {
		t.Fatalf("another account's reference resolved: %v %v", found, err)
	}
	// The original failure's reference now finds the bundle, for its owner only; an unlisted one does not.
	if found, err := uploaded(userA, clientFailure); err != nil || found != userA {
		t.Fatalf("the client-only failure reference does not find its uploaded bundle: %v %v", found, err)
	}
	if found, err := uploaded(userB, clientFailure); err != nil || found != "" {
		t.Fatalf("another account found the failure reference: %v %v", found, err)
	}
	if found, err := uploaded(userA, supportreport.NewReference()); err != nil || found != "" {
		t.Fatalf("an unlisted reference resolved: %v %v", found, err)
	}
	if found, err := service.Find(ctx, "", clientFailure); err != nil || found.Bytes != intent.Bytes || found.ObjectKey != intent.ObjectKey || !found.RetainUntil.Equal(intent.RetainUntil) || found.UploadedAt.IsZero() {
		t.Fatalf("what an operator sees of the bundle: %+v %v", found, err)
	}
	var completionAudits int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_type='diagnostic_upload' AND resource_id=$1 AND event_type='diagnostics.uploaded'`, intent.ID).Scan(&completionAudits); err != nil {
		t.Fatal(err)
	}
	if completionAudits != 1 {
		t.Fatalf("completion audits=%d", completionAudits)
	}
	expiring := request
	expiring.OperationKey += "-expired"
	expiring.CorrelationID = "support_fedcba98-7654-4210-8edc-ba9876543210"
	expiredIntent, _, err := service.Create(ctx, expiring)
	if err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return expiredIntent.ExpiresAt }
	if _, err := service.Complete(ctx, userA, expiredIntent.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired completion=%v", err)
	}
	if _, _, err := service.Create(ctx, expiring); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired replay=%v", err)
	}
	if err := service.Cleanup(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var expiredState string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.diagnostic_upload_intents WHERE id=$1`, expiredIntent.ID).Scan(&expiredState); err != nil || expiredState != "expired" {
		t.Fatalf("expired state=%q error=%v", expiredState, err)
	}
	service.clock = func() time.Time { return expiredIntent.RetainUntil }
	if err := service.Cleanup(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var retainedRows int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.diagnostic_upload_intents WHERE id IN ($1,$2)`, intent.ID, expiredIntent.ID).Scan(&retainedRows); err != nil || retainedRows != 0 {
		t.Fatalf("retained rows=%d error=%v", retainedRows, err)
	}
	if len(objects.deleted) < 2 {
		t.Fatalf("deleted objects=%v", objects.deleted)
	}
	_ = clientB
}

// The daily byte limits hold in the database: the intent that would cross a machine's or an account's bytes is
// refused and stores nothing, a replay of an accepted intent is not charged again, another account is unaffected,
// and the window rolls.
func TestSQLRepositoryDailyByteLimits(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN to run diagnostic upload repository integration tests")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := fmt.Sprint(time.Now().UnixNano())
	userA, userB := "diag_limit_a_"+suffix, "diag_limit_b_"+suffix
	sessions := map[string]string{"diag_limit_a1_" + suffix: userA, "diag_limit_a2_" + suffix: userA, "diag_limit_b1_" + suffix: userB}
	for _, userID := range []string{userA, userB} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+userID, userID+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	for session, userID := range sessions {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.cli_client_sessions (id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES ($1,$2,$3,'Diagnostics test','desktop','test',ARRAY['diagnostics:upload'],'active',$4,$4)`, session, userID, "client_"+session, now); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewSQLRepository(store, audit.NewWriter(store))
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(repository, &integrationObjects{metadata: make(map[string]ObjectMetadata)})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.SetDailyByteLimits(DailyByteLimits{Machine: 2 * MaximumBundleBytes, Account: 3 * MaximumBundleBytes}); err != nil {
		t.Fatal(err)
	}
	service.clock = func() time.Time { return now }
	operation := 0
	create := func(session string, bytes int64) (CreateRequest, error) {
		operation++
		request := validRequest()
		request.UserID, request.CLIClientSessionID, request.Bytes = sessions[session], session, bytes
		request.OperationKey, request.CorrelationID = fmt.Sprintf("diagnostic-limit-%s-%d", suffix, operation), supportreport.NewReference()
		_, _, err := service.Create(ctx, request)
		return request, err
	}
	stored := func(userID string) (count int) {
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.diagnostic_upload_intents WHERE user_id=$1`, userID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	refused := func(err error, want time.Duration) {
		t.Helper()
		var limited *LimitError
		if !errors.As(err, &limited) || limited.RetryAfter != want {
			t.Fatalf("error %v, want a LimitError with RetryAfter %v", err, want)
		}
	}
	a1, a2, b1 := "diag_limit_a1_"+suffix, "diag_limit_a2_"+suffix, "diag_limit_b1_"+suffix
	first, err := create(a1, MaximumBundleBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := create(a1, MaximumBundleBytes); err != nil {
		t.Fatal(err)
	}
	_, err = create(a1, 1)
	refused(err, DailyWindow)
	if got := stored(userA); got != 2 {
		t.Fatalf("a refused intent was stored: %d intents, want 2", got)
	}
	if _, _, err := service.Create(ctx, first); err != nil { // the replay of an accepted intent is not charged again
		t.Fatalf("replay at the machine limit: %v", err)
	}
	if _, err := create(a2, MaximumBundleBytes); err != nil {
		t.Fatalf("the account's second machine within the account limit: %v", err)
	}
	_, err = create(a2, 1)
	refused(err, DailyWindow)
	if _, err := create(b1, MaximumBundleBytes); err != nil {
		t.Fatalf("another account was limited: %v", err)
	}
	if got := stored(userA); got != 3 {
		t.Fatalf("account A has %d intents, want 3", got)
	}
	service.clock = func() time.Time { return now.Add(DailyWindow) } // the earlier charges have left the window
	if _, err := create(a1, MaximumBundleBytes); err != nil {
		t.Fatalf("after the window rolled: %v", err)
	}
}
