package diagnosticuploads

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	MaximumBundleBytes = 25 << 20
	IntentLifetime     = 15 * time.Minute
	// Retention is how long a bundle is kept. The privacy page, pb help, the docs and the API description say it too.
	Retention = 14 * 24 * time.Hour
	// DownloadLifetime is how long an operator's download link works.
	DownloadLifetime = time.Minute
	// DailyWindow is the rolling window of DailyByteLimits; retention never drops a row before it leaves it.
	DailyWindow = 24 * time.Hour
)

var (
	ErrInvalid             = errors.New("invalid diagnostic upload request")
	ErrIdempotencyConflict = errors.New("idempotency key conflicts with an existing diagnostic upload")
	ErrNotFound            = errors.New("diagnostic upload intent not found")
	ErrExpired             = errors.New("diagnostic upload intent expired")
	ErrUploadMismatch      = errors.New("diagnostic upload does not match its intent")
	ErrUnavailable         = errors.New("diagnostic upload storage unavailable")
	// ErrNoStorage: this server has no file storage.
	ErrNoStorage = errors.New("this server has no file storage")
	// ErrFileMissing: the bundle is still listed, but its file is not in the storage.
	ErrFileMissing = errors.New("diagnostic upload file is missing from storage")
)

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type CreateRequest struct {
	UserID             string
	CLIClientSessionID string
	OperationKey       string
	CorrelationID      string
	Bytes              int64
	SHA256             string
	Categories         []string
	// FailureReferences are the support references of the failures the bundle carries, listed by the client
	// (never parsed from bundle text): a lookup by any of them finds the upload.
	FailureReferences []string
}

// MaximumFailureReferences bounds the failure references one bundle is indexed under.
const MaximumFailureReferences = 64

type Intent struct {
	ID                 string
	UserID             string
	CLIClientSessionID string
	OperationKey       string
	RequestHash        [32]byte
	CorrelationID      string
	ObjectKey          string
	Bytes              int64
	SHA256             [32]byte
	Categories         []string
	State              string
	CreatedAt          time.Time
	ExpiresAt          time.Time
	RetainUntil        time.Time
	UploadedAt         time.Time
	ObjectETag         string
}

// DailyByteLimits bound the bundle bytes the intents of one machine (CLI session) and of one account (user)
// authorize in any DailyWindow (config RateLimits.DiagnosticUpload*BytesPerDay). Zero is no limit (tests only).
type DailyByteLimits struct{ Machine, Account int64 }

// LimitError refuses an intent that would take its machine or account past DailyByteLimits. Nothing is reserved
// or charged; RetryAfter is when enough of the window's earliest charges have left it.
type LimitError struct{ RetryAfter time.Duration }

func (e *LimitError) Error() string { return "diagnostic upload daily byte limit reached" }

// Charge is one intent's authorized bytes, counted against DailyByteLimits while it is in the window.
type Charge struct {
	CLIClientSessionID string
	CreatedAt          time.Time
	Bytes              int64
}

// CheckDailyLimits refuses proposed with a LimitError when, with the account's charges of the window (oldest
// first), its machine or account would go past limits.
func CheckDailyLimits(charges []Charge, proposed Intent, limits DailyByteLimits) error {
	machine := untilFits(charges, func(c Charge) bool { return c.CLIClientSessionID == proposed.CLIClientSessionID }, proposed, limits.Machine)
	account := untilFits(charges, func(Charge) bool { return true }, proposed, limits.Account)
	if wait := max(machine, account); wait > 0 {
		return &LimitError{RetryAfter: wait}
	}
	return nil
}

func untilFits(charges []Charge, counts func(Charge) bool, proposed Intent, limit int64) time.Duration {
	if limit <= 0 {
		return 0
	}
	over := proposed.Bytes - limit
	for _, c := range charges {
		if counts(c) {
			over += c.Bytes
		}
	}
	if over <= 0 {
		return 0
	}
	for _, c := range charges {
		if counts(c) {
			if over -= c.Bytes; over <= 0 {
				return max(time.Second, c.CreatedAt.Add(DailyWindow).Sub(proposed.CreatedAt))
			}
		}
	}
	return DailyWindow // the bundle alone is larger than the limit
}

type UploadAuthority struct {
	URL     string
	Headers map[string]string
}

type ObjectMetadata struct {
	Bytes  int64
	SHA256 [32]byte
	ETag   string
}

type Repository interface {
	// Reserve returns the existing intent of the operation, or stores proposed unless it would cross limits
	// (CheckDailyLimits, with the account's reservations serialized).
	Reserve(context.Context, CreateRequest, [32]byte, Intent, DailyByteLimits) (Intent, error)
	Get(context.Context, string, string) (Intent, error)
	Complete(context.Context, string, string, ObjectMetadata, time.Time) (Intent, error)
	// Find returns the upload with this support reference, or ErrNotFound: the user's, or anyone's without one. A finished
	// upload comes first, then the one the reference is the own of, then the newest.
	Find(ctx context.Context, userID, reference string) (Intent, error)
}

type ObjectStore interface {
	AuthorizePut(context.Context, string, int64, [32]byte, time.Time) (UploadAuthority, error)
	Stat(context.Context, string) (ObjectMetadata, error)
	// AuthorizeGet signs a link that downloads the object as fileName until lifetime is over.
	AuthorizeGet(ctx context.Context, objectKey, fileName string, lifetime time.Duration) (string, error)
}

type CleanupItem struct {
	ID          string
	ObjectKey   string
	State       string
	ExpiresAt   time.Time
	RetainUntil time.Time
}

type CleanupRepository interface {
	CleanupCandidates(context.Context, time.Time, int) ([]CleanupItem, error)
	MarkExpired(context.Context, string, time.Time) error
	DeleteRetained(context.Context, string, time.Time) error
}

type ObjectCleaner interface {
	Delete(context.Context, string) error
}

type Service struct {
	repository Repository
	objects    ObjectStore
	clock      func() time.Time
	random     func([]byte) error
	limits     DailyByteLimits
}

func New(repository Repository, objects ObjectStore) (*Service, error) {
	if repository == nil || objects == nil {
		return nil, ErrInvalid
	}
	return &Service{repository: repository, objects: objects, clock: time.Now, random: randomBytes}, nil
}

// SetDailyByteLimits sets the daily byte limits; each must fit at least one bundle of MaximumBundleBytes.
func (s *Service) SetDailyByteLimits(limits DailyByteLimits) error {
	if s == nil || limits.Machine < MaximumBundleBytes || limits.Account < MaximumBundleBytes {
		return ErrInvalid
	}
	s.limits = limits
	return nil
}

func (s *Service) Create(ctx context.Context, request CreateRequest) (Intent, UploadAuthority, error) {
	request, digest, err := normalizeRequest(request)
	if err != nil {
		return Intent{}, UploadAuthority{}, err
	}
	now := s.clock().UTC()
	id, err := s.randomID("diagnostic")
	if err != nil {
		return Intent{}, UploadAuthority{}, err
	}
	objectNonce, err := s.randomID("")
	if err != nil {
		return Intent{}, UploadAuthority{}, err
	}
	proposed := Intent{
		ID: id, UserID: request.UserID, CLIClientSessionID: request.CLIClientSessionID,
		OperationKey: request.OperationKey, RequestHash: digest, CorrelationID: request.CorrelationID,
		ObjectKey: "diagnostics/" + id + "/" + objectNonce + ".zip", Bytes: request.Bytes,
		SHA256: mustDecodeSHA256(request.SHA256), Categories: slices.Clone(request.Categories), State: "pending",
		CreatedAt: now, ExpiresAt: now.Add(IntentLifetime), RetainUntil: now.Add(Retention),
	}
	intent, err := s.repository.Reserve(ctx, request, digest, proposed, s.limits)
	if err != nil {
		return Intent{}, UploadAuthority{}, err
	}
	if intent.State == "expired" || !intent.ExpiresAt.After(now) {
		return Intent{}, UploadAuthority{}, ErrExpired
	}
	if intent.State == "uploaded" {
		return intent, UploadAuthority{}, nil
	}
	authority, err := s.objects.AuthorizePut(ctx, intent.ObjectKey, intent.Bytes, intent.SHA256, intent.ExpiresAt)
	if err != nil {
		return Intent{}, UploadAuthority{}, errors.Join(ErrUnavailable, err)
	}
	if err := validateAuthority(authority); err != nil {
		return Intent{}, UploadAuthority{}, errors.Join(ErrUnavailable, err)
	}
	return intent, authority, nil
}

// Find returns the diagnostic bundle sent under this support reference, finished or not, so the reference resolves in the
// support lookup although the upload is not a fault. ErrNotFound: there is none, or its time is over. Without a userID it is
// anyone's: for operators only.
func (s *Service) Find(ctx context.Context, userID, reference string) (Intent, error) {
	if s == nil || !supportreport.ValidReference(reference) || (userID != "" && !validIdentifier(userID, 1, 128)) {
		return Intent{}, ErrInvalid
	}
	intent, err := s.repository.Find(ctx, userID, reference)
	if err == nil && !intent.RetainUntil.After(s.clock()) {
		return Intent{}, ErrNotFound
	}
	return intent, err
}

// Download signs a short-lived link to the finished bundle of this support reference: for operators only.
func (s *Service) Download(ctx context.Context, reference string) (Intent, string, error) {
	intent, err := s.Find(ctx, "", reference)
	if err != nil {
		return Intent{}, "", err
	}
	if intent.State != "uploaded" {
		return Intent{}, "", ErrNotFound
	}
	if _, err := s.objects.Stat(ctx, intent.ObjectKey); errors.Is(err, ErrNotFound) {
		return Intent{}, "", ErrFileMissing
	} else if err != nil {
		return Intent{}, "", errors.Join(ErrUnavailable, err)
	}
	link, err := s.objects.AuthorizeGet(ctx, intent.ObjectKey, "paperboat-"+reference+".zip", DownloadLifetime)
	if err != nil {
		return Intent{}, "", errors.Join(ErrUnavailable, err)
	}
	return intent, link, nil
}

func (s *Service) Complete(ctx context.Context, userID, intentID string) (Intent, error) {
	if !validIdentifier(userID, 1, 128) || !validIdentifier(intentID, 1, 128) {
		return Intent{}, ErrInvalid
	}
	intent, err := s.repository.Get(ctx, userID, intentID)
	if err != nil {
		return Intent{}, err
	}
	if intent.State == "uploaded" {
		return intent, nil
	}
	now := s.clock().UTC()
	if intent.State != "pending" || !intent.ExpiresAt.After(now) {
		return Intent{}, ErrExpired
	}
	metadata, err := s.objects.Stat(ctx, intent.ObjectKey)
	if err != nil {
		return Intent{}, errors.Join(ErrUnavailable, err)
	}
	if metadata.Bytes != intent.Bytes || metadata.SHA256 != intent.SHA256 || !validETag(metadata.ETag) {
		return Intent{}, ErrUploadMismatch
	}
	return s.repository.Complete(ctx, userID, intentID, metadata, now)
}

func (s *Service) Cleanup(ctx context.Context, limit int) error {
	repository, repositoryOK := s.repository.(CleanupRepository)
	objects, objectsOK := s.objects.(ObjectCleaner)
	if !repositoryOK || !objectsOK || limit < 1 || limit > 1000 {
		return ErrInvalid
	}
	now := s.clock().UTC()
	items, err := repository.CleanupCandidates(ctx, now, limit)
	if err != nil {
		return err
	}
	var result error
	for _, item := range items {
		if err := objects.Delete(ctx, item.ObjectKey); errors.Is(err, ErrNoStorage) {
			return result // the uploads wait until the server has one again
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			result = errors.Join(result, fmt.Errorf("delete diagnostic object %s: %w", item.ID, err))
			continue
		}
		if !item.RetainUntil.After(now) {
			result = errors.Join(result, repository.DeleteRetained(ctx, item.ID, now))
		} else if item.State == "pending" && !item.ExpiresAt.After(now) {
			result = errors.Join(result, repository.MarkExpired(ctx, item.ID, now))
		}
	}
	return result
}

func (s *Service) Worker(interval time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		if interval <= 0 || interval > time.Hour {
			return ErrInvalid
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			finishProgress := workers.BeginIteration(ctx, interval)
			cycleErr := func() error {
				if err := s.Cleanup(ctx, 100); err != nil {
					workers.IterationFailure(ctx, "diagnostic_upload_cleanup", "diagnostic_cleanup_failed", err)
				}

				return nil
			}()
			finishProgress(cycleErr)
			if cycleErr != nil {
				return cycleErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
}

func normalizeRequest(request CreateRequest) (CreateRequest, [32]byte, error) {
	request.UserID = strings.TrimSpace(request.UserID)
	request.CLIClientSessionID = strings.TrimSpace(request.CLIClientSessionID)
	request.OperationKey = strings.TrimSpace(request.OperationKey)
	request.CorrelationID = strings.TrimSpace(request.CorrelationID)
	request.SHA256 = strings.ToLower(strings.TrimSpace(request.SHA256))
	references, ok := normalizeFailureReferences(request.FailureReferences, request.CorrelationID)
	if !ok {
		return CreateRequest{}, [32]byte{}, ErrInvalid
	}
	request.FailureReferences = references
	if !validIdentifier(request.UserID, 1, 128) || !validIdentifier(request.CLIClientSessionID, 1, 128) ||
		len(request.OperationKey) < 16 || len(request.OperationKey) > 200 || request.Bytes < 1 || request.Bytes > MaximumBundleBytes ||
		!supportreport.ValidReference(request.CorrelationID) ||
		!validLowerHex(request.SHA256, 64) || !slices.Equal(request.Categories, []string{"manifest", "recent_events", "redacted_events", "status"}) {
		return CreateRequest{}, [32]byte{}, ErrInvalid
	}
	canonical, err := json.Marshal(struct {
		Schema             string   `json:"schema"`
		CLIClientSessionID string   `json:"cli_client_session_id"`
		CorrelationID      string   `json:"correlation_id"`
		Bytes              int64    `json:"bytes"`
		SHA256             string   `json:"sha256"`
		Categories         []string `json:"categories"`
		FailureReferences  []string `json:"failure_references"`
	}{"paperboat.diagnostic-upload-intent-request/v1", request.CLIClientSessionID, request.CorrelationID, request.Bytes, request.SHA256, request.Categories, request.FailureReferences})
	if err != nil {
		return CreateRequest{}, [32]byte{}, err
	}
	return request, sha256.Sum256(canonical), nil
}

// normalizeFailureReferences keeps valid, distinct references other than the upload's own, in order.
func normalizeFailureReferences(references []string, own string) ([]string, bool) {
	if len(references) > MaximumFailureReferences {
		return nil, false
	}
	out := make([]string, 0, len(references))
	for _, reference := range references {
		reference = strings.TrimSpace(reference)
		if !supportreport.ValidReference(reference) {
			return nil, false
		}
		if reference != own && !slices.Contains(out, reference) {
			out = append(out, reference)
		}
	}
	return out, true
}

func validateAuthority(authority UploadAuthority) error {
	if !strings.HasPrefix(authority.URL, "https://") || len(authority.URL) > 8192 || len(authority.Headers) == 0 || len(authority.Headers) > 8 {
		return ErrInvalid
	}
	for name, value := range authority.Headers {
		if len(name) == 0 || len(name) > 128 || len(value) == 0 || len(value) > 1024 || strings.ContainsAny(name+value, "\r\n") {
			return ErrInvalid
		}
	}
	return nil
}

func (s *Service) randomID(prefix string) (string, error) {
	var raw [16]byte
	if err := s.random(raw[:]); err != nil {
		return "", fmt.Errorf("generate diagnostic upload identifier: %w", err)
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	value, err := uuid.FromBytes(raw[:])
	if err != nil {
		return "", err
	}
	if prefix == "" {
		return value.String(), nil
	}
	return prefix + "_" + value.String(), nil
}

func randomBytes(buffer []byte) error { _, err := rand.Read(buffer); return err }
func mustDecodeSHA256(value string) (result [32]byte) {
	decoded, _ := hex.DecodeString(value)
	copy(result[:], decoded)
	return
}
func validIdentifier(value string, minimum, maximum int) bool {
	return len(value) >= minimum && len(value) <= maximum && identifierPattern.MatchString(value)
}
func validLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func validETag(value string) bool {
	return len(value) >= 1 && len(value) <= 256 && !strings.ContainsAny(value, "\r\n")
}
