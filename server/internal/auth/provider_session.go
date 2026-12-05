package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

var ErrWorkOSTemporarilyUnavailable = errors.New("workos session could not be refreshed")

const workOSSessionSelect = `SELECT s.id, s.user_id, s.workos_refresh_token_ciphertext, s.workos_access_expires_at, s.version
		FROM paperboat.sessions s JOIN paperboat.users u ON u.id=s.user_id
		WHERE s.session_hash=$1 AND s.workos_session_id=$2 AND coalesce(s.workos_subject,u.workos_subject)=$3
		AND u.status='active' AND s.revoked_at IS NULL AND s.expires_at>now()`

// workOSRevokeGrace lets a concurrent rotation's short write land before a refusal revokes.
const workOSRevokeGrace = time.Second

type workOSSessionRow struct {
	id, userID string
	ciphertext []byte
	expiresAt  sql.NullTime
	version    int64
}

// refreshWorkOSSession rotates the WorkOS refresh token without holding a database
// transaction across the provider call. Requests for one session share a single call
// in this process (as teleport lib/web/sessions.go sessionGroup does); across processes
// the write is a compare-and-set on the session version, so a lost race keeps the token
// another process stored and never overwrites or revokes a newer rotation.
func (s *Service) refreshWorkOSSession(ctx context.Context, sessionHash, subject, sessionID string) error {
	refresher, ok := s.verifier.(interface {
		RefreshSession(context.Context, string) (WorkOSProfile, error)
	})
	if !ok {
		return ErrWorkOSTemporarilyUnavailable
	}
	row, fresh, err := s.readWorkOSSession(ctx, sessionHash, subject, sessionID)
	if err != nil || fresh {
		return err
	}
	// One caller's cancellation must not fail the others waiting on the shared call;
	// the provider timeout below still bounds it.
	result := s.workOSRefresh.DoChan(row.id, func() (any, error) {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return nil, s.rotateWorkOSSession(shared, refresher.RefreshSession, sessionHash, subject, sessionID)
	})
	select {
	case r := <-result:
		return r.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) readWorkOSSession(ctx context.Context, sessionHash, subject, sessionID string) (workOSSessionRow, bool, error) {
	var row workOSSessionRow
	err := s.db.SQL().QueryRowContext(ctx, workOSSessionSelect, sessionHash, sessionID, subject).
		Scan(&row.id, &row.userID, &row.ciphertext, &row.expiresAt, &row.version)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, ErrUnauthenticated
	}
	if err != nil {
		return row, false, err
	}
	if len(row.ciphertext) == 0 || !row.expiresAt.Valid {
		return row, false, ErrUnauthenticated
	}
	return row, s.now().Add(10 * time.Second).Before(row.expiresAt.Time), nil
}

func (s *Service) rotateWorkOSSession(ctx context.Context, refresh func(context.Context, string) (WorkOSProfile, error), sessionHash, subject, sessionID string) error {
	// Re-read inside the shared call: a request that waited on an earlier flight sees its result.
	row, fresh, err := s.readWorkOSSession(ctx, sessionHash, subject, sessionID)
	if err != nil || fresh {
		return err
	}
	refreshToken, err := secrets.Decrypt(s.providerEncryptionKey, row.ciphertext)
	if err != nil {
		return fmt.Errorf("decrypt workos refresh credential: %w", err)
	}
	providerCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var profile WorkOSProfile
	attempt := 0
	for ; attempt < 2; attempt++ {
		profile, err = refresh(providerCtx, refreshToken)
		if err == nil || errors.Is(err, ErrWorkOSInvalidSession) || attempt == 1 {
			break
		}
		select {
		case <-providerCtx.Done():
			return errors.Join(ErrWorkOSTemporarilyUnavailable, providerCtx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	// A refusal after a failed first try may mean that try used the token: not proof of an ended session.
	if err != nil && (!errors.Is(err, ErrWorkOSInvalidSession) || attempt > 0) {
		return errors.Join(ErrWorkOSTemporarilyUnavailable, err, providerCtx.Err())
	}
	if err != nil {
		return s.revokeWorkOSSession(ctx, row, sessionHash, subject, sessionID)
	}
	if profile.Subject != subject || profile.SessionID != sessionID || strings.TrimSpace(profile.Email) == "" || profile.Impersonator ||
		profile.RefreshToken == "" || !s.now().Before(profile.AccessExpiresAt) {
		// A profile that fails these checks ends the session whatever was stored meanwhile.
		if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.sessions SET revoked_at=now(), workos_refresh_token_ciphertext=NULL, updated_at=now(), version=version+1 WHERE id=$1`, row.id); err != nil {
			return err
		}
		return ErrUnauthenticated
	}
	replacement, err := secrets.Encrypt(s.providerEncryptionKey, profile.RefreshToken)
	if err != nil {
		return err
	}
	tx, err := s.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE paperboat.sessions SET workos_refresh_token_ciphertext=$1,
		workos_access_expires_at=$2, updated_at=now(), version=version+1
		WHERE id=$3 AND version=$4 AND revoked_at IS NULL`, replacement, profile.AccessExpiresAt, row.id, row.version)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return s.afterLostWorkOSRace(ctx, sessionHash, subject, sessionID)
	}
	// The verified email is an authorization input for shared browser resources.
	// Refresh it atomically with provider credentials before this request continues.
	// A provider email changed to another account's address ends this session
	// (the next sign-in is refused with email_already_registered) instead of
	// giving this account that address.
	// Only an address change is checked. It takes the sign-in address lock with
	// a try (this transaction already holds the session row, and ban takes the
	// address lock before sessions): when busy, or when the address belongs to
	// another account, the session ends and the next sign-in decides.
	email := strings.ToLower(strings.TrimSpace(profile.Email))
	var changed bool
	if err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$2 AND
		coalesce(canonical_email,paperboat.canonical_email_address(primary_email))=paperboat.canonical_email_address($1))`, email, row.userID).Scan(&changed); err != nil {
		return err
	}
	if changed {
		var locked, taken bool
		if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended(paperboat.canonical_email_address($1),174))`, email).Scan(&locked); err != nil {
			return err
		}
		if locked {
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id<>$2 AND
		(canonical_email=paperboat.canonical_email_address($1) OR paperboat.canonical_email_address(primary_email)=paperboat.canonical_email_address($1)))`, email, row.userID).Scan(&taken); err != nil {
				return err
			}
		}
		if !locked || taken {
			if _, err = tx.ExecContext(ctx, `UPDATE paperboat.sessions SET revoked_at=now(), workos_refresh_token_ciphertext=NULL, updated_at=now(), version=version+1 WHERE id=$1`, row.id); err != nil {
				return err
			}
			if err = tx.Commit(); err != nil {
				return err
			}
			return ErrUnauthenticated
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE paperboat.users SET canonical_email=CASE WHEN canonical_email IS NULL THEN NULL ELSE paperboat.canonical_email_address($1) END, primary_email=$1, email_verified=$2,
		updated_at=now(), version=version+1 WHERE id=$3`, strings.ToLower(strings.TrimSpace(profile.Email)), profile.EmailVerified, row.userID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE paperboat.user_identities SET email=$1, updated_at=now()
		WHERE user_id=$2 AND provider='workos' AND provider_subject=$3`, strings.ToLower(strings.TrimSpace(profile.Email)), row.userID, subject); err != nil {
		return err
	}
	return tx.Commit()
}

// revokeWorkOSSession ends a session WorkOS refused, unless another process rotated it
// meanwhile: then the refusal was for the superseded token and the stored one stands.
func (s *Service) revokeWorkOSSession(ctx context.Context, row workOSSessionRow, sessionHash, subject, sessionID string) error {
	// Another server may have sent the same token first and be about to store its rotation
	// (its refusal reached us before its write). Give that short write time to land.
	// shortcut: a fixed grace, not a cross-process lock; use an advisory lock if logs show revokes racing rotations.
	select {
	case <-ctx.Done():
		return errors.Join(ErrWorkOSTemporarilyUnavailable, ctx.Err())
	case <-time.After(workOSRevokeGrace):
	}
	result, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.sessions SET revoked_at=now(), workos_refresh_token_ciphertext=NULL, updated_at=now(), version=version+1
		WHERE id=$1 AND version=$2`, row.id, row.version)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return s.afterLostWorkOSRace(ctx, sessionHash, subject, sessionID)
	}
	return ErrUnauthenticated
}

// afterLostWorkOSRace accepts the session another writer stored if it is still valid and fresh.
func (s *Service) afterLostWorkOSRace(ctx context.Context, sessionHash, subject, sessionID string) error {
	_, fresh, err := s.readWorkOSSession(ctx, sessionHash, subject, sessionID)
	if err != nil {
		return err
	}
	if !fresh {
		return ErrWorkOSTemporarilyUnavailable
	}
	return nil
}
