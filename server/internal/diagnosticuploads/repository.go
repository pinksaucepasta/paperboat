// Package diagnosticuploads implements diagnostic bundle uploads: a user creates an upload Intent, the
// client uploads the bundle straight to S3-compatible object storage with a presigned request, and the
// server records its metadata, indexes it by failure reference and cleans up expired or abandoned
// objects. The Repository and ObjectStore interfaces keep storage replaceable in tests.
package diagnosticuploads

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

type SQLRepository struct {
	store *db.DB
	audit *audit.Writer
}

func NewSQLRepository(store *db.DB, writer *audit.Writer) (*SQLRepository, error) {
	if store == nil || writer == nil {
		return nil, ErrInvalid
	}
	return &SQLRepository{store: store, audit: writer}, nil
}

func (r *SQLRepository) Reserve(ctx context.Context, request CreateRequest, hash [32]byte, proposed Intent, limits DailyByteLimits) (Intent, error) {
	var result Intent
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		existing, err := tx.Queries().GetDiagnosticUploadIntentByOperationForUpdate(ctx, dbsqlc.GetDiagnosticUploadIntentByOperationForUpdateParams{UserID: request.UserID, OperationKey: request.OperationKey})
		if err == nil {
			if !bytes.Equal(existing.RequestHash, hash[:]) {
				return ErrIdempotencyConflict
			}
			result = intentFromRow(existing)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := checkDailyLimits(ctx, tx, proposed, limits); err != nil {
			return err
		}
		row, err := tx.Queries().CreateDiagnosticUploadIntent(ctx, dbsqlc.CreateDiagnosticUploadIntentParams{
			ID: proposed.ID, UserID: proposed.UserID, CLIClientSessionID: proposed.CLIClientSessionID,
			OperationKey: proposed.OperationKey, RequestHash: hash[:], CorrelationID: proposed.CorrelationID,
			ObjectKey: proposed.ObjectKey, ExpectedBytes: proposed.Bytes, Sha256: proposed.SHA256[:],
			Categories: proposed.Categories, FailureReferences: request.FailureReferences, ExpiresAt: proposed.ExpiresAt, RetainUntil: proposed.RetainUntil, CreatedAt: proposed.CreatedAt,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: proposed.UserID, ActorType: audit.ActorUser,
			EventType: "diagnostics.allowed", ResourceType: "diagnostic_upload", ResourceID: proposed.ID,
			IdempotencyKey: proposed.OperationKey, Metadata: map[string]any{"bytes": proposed.Bytes, "correlation_id": proposed.CorrelationID, "expires_at": proposed.ExpiresAt}}); err != nil {
			return err
		}
		result = intentFromRow(row)
		return nil
	})
	return result, err
}

// checkDailyLimits refuses proposed when it would cross limits. Reserve's transaction is serializable, so two
// reservations at once cannot both fit: one is rolled back and replayed. The window holds at most the account's
// request limit of rows (20 an hour).
func checkDailyLimits(ctx context.Context, tx *db.Tx, proposed Intent, limits DailyByteLimits) error {
	if limits == (DailyByteLimits{}) {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT cli_client_session_id, created_at, expected_bytes FROM paperboat.diagnostic_upload_intents
		WHERE user_id=$1 AND created_at > $2 ORDER BY created_at, id`, proposed.UserID, proposed.CreatedAt.Add(-DailyWindow))
	if err != nil {
		return err
	}
	defer rows.Close()
	var charges []Charge
	for rows.Next() {
		var c Charge
		if err := rows.Scan(&c.CLIClientSessionID, &c.CreatedAt, &c.Bytes); err != nil {
			return err
		}
		charges = append(charges, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return CheckDailyLimits(charges, proposed, limits)
}

func (r *SQLRepository) Get(ctx context.Context, userID, intentID string) (Intent, error) {
	var result Intent
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		row, err := tx.Queries().GetDiagnosticUploadIntentForUserForUpdate(ctx, dbsqlc.GetDiagnosticUploadIntentForUserForUpdateParams{ID: intentID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		result = intentFromRow(row)
		return nil
	})
	return result, err
}

func (r *SQLRepository) Find(ctx context.Context, userID, reference string) (Intent, error) {
	var found Intent
	var uploadedAt sql.NullTime
	err := r.store.SQL().QueryRowContext(ctx, `SELECT id,user_id,object_key,expected_bytes,state,created_at,uploaded_at,retain_until FROM (
 SELECT *,true AS own FROM paperboat.diagnostic_upload_intents WHERE correlation_id=$2
 UNION ALL SELECT *,false FROM paperboat.diagnostic_upload_intents WHERE state='uploaded' AND failure_references @> ARRAY[$2::text]
) found WHERE $1::text='' OR user_id=$1 ORDER BY state='uploaded' DESC,own DESC,created_at DESC LIMIT 1`, userID, reference).
		Scan(&found.ID, &found.UserID, &found.ObjectKey, &found.Bytes, &found.State, &found.CreatedAt, &uploadedAt, &found.RetainUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return Intent{}, ErrNotFound
	}
	found.UploadedAt = uploadedAt.Time
	return found, err
}

func (r *SQLRepository) Complete(ctx context.Context, userID, intentID string, metadata ObjectMetadata, now time.Time) (Intent, error) {
	var result Intent
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		current, err := tx.Queries().GetDiagnosticUploadIntentForUserForUpdate(ctx, dbsqlc.GetDiagnosticUploadIntentForUserForUpdateParams{ID: intentID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if current.State == "uploaded" {
			result = intentFromRow(current)
			return nil
		}
		if current.State != "pending" || !current.ExpiresAt.After(now) {
			return ErrExpired
		}
		if current.ExpectedBytes != metadata.Bytes || !bytes.Equal(current.Sha256, metadata.SHA256[:]) {
			return ErrUploadMismatch
		}
		row, err := tx.Queries().CompleteDiagnosticUploadIntent(ctx, dbsqlc.CompleteDiagnosticUploadIntentParams{UploadedAt: sql.NullTime{Time: now, Valid: true}, ObjectEtag: sql.NullString{String: metadata.ETag, Valid: true}, ID: intentID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrExpired
		}
		if err != nil {
			return err
		}
		if err := r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser,
			EventType: "diagnostics.uploaded", ResourceType: "diagnostic_upload", ResourceID: intentID,
			IdempotencyKey: current.OperationKey + ":completed", Metadata: map[string]any{"bytes": current.ExpectedBytes, "correlation_id": current.CorrelationID}}); err != nil {
			return err
		}
		result = intentFromRow(row)
		return nil
	})
	return result, err
}

func (r *SQLRepository) CleanupCandidates(ctx context.Context, now time.Time, limit int) ([]CleanupItem, error) {
	rows, err := r.store.Queries().ListDiagnosticUploadCleanupCandidates(ctx, dbsqlc.ListDiagnosticUploadCleanupCandidatesParams{Now: now, RowLimit: int32(limit)})
	if err != nil {
		return nil, err
	}
	result := make([]CleanupItem, 0, len(rows))
	for _, row := range rows {
		result = append(result, CleanupItem{ID: row.ID, ObjectKey: row.ObjectKey, State: row.State, ExpiresAt: row.ExpiresAt, RetainUntil: row.RetainUntil})
	}
	return result, nil
}

func (r *SQLRepository) MarkExpired(ctx context.Context, id string, now time.Time) error {
	_, err := r.store.Queries().MarkDiagnosticUploadIntentExpired(ctx, dbsqlc.MarkDiagnosticUploadIntentExpiredParams{ID: id, Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (r *SQLRepository) DeleteRetained(ctx context.Context, id string, now time.Time) error {
	_, err := r.store.Queries().DeleteRetainedDiagnosticUploadIntent(ctx, dbsqlc.DeleteRetainedDiagnosticUploadIntentParams{ID: id, Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func intentFromRow(row dbsqlc.DiagnosticUploadIntent) Intent {
	result := Intent{ID: row.ID, UserID: row.UserID, CLIClientSessionID: row.CLIClientSessionID, OperationKey: row.OperationKey,
		CorrelationID: row.CorrelationID, ObjectKey: row.ObjectKey, Bytes: row.ExpectedBytes, Categories: append([]string(nil), row.Categories...),
		State: row.State, CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt, RetainUntil: row.RetainUntil}
	copy(result.RequestHash[:], row.RequestHash)
	copy(result.SHA256[:], row.Sha256)
	if row.UploadedAt.Valid {
		result.UploadedAt = row.UploadedAt.Time
	}
	if row.ObjectEtag.Valid {
		result.ObjectETag = row.ObjectEtag.String
	}
	return result
}
