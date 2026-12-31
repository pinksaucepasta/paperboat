package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

var ErrSignInUnavailable = errors.New("provider session could not be refreshed")

const providerSessionSelect = `SELECT s.id, s.user_id, s.workos_refresh_token_ciphertext, s.workos_access_expires_at, s.version
		FROM paperboat.sessions s JOIN paperboat.users u ON u.id=s.user_id
		WHERE s.session_hash=$1 AND s.workos_session_id=$2 AND coalesce(s.workos_subject,u.workos_subject)=$3
		AND u.status='active' AND s.revoked_at IS NULL AND s.expires_at>now()`

// providerRefreshLease is how long one process may hold a session's refresh. It outlasts the
// whole shared refresh (providerRefreshDeadline), so a live holder never loses its lease;
// a crashed holder's lease simply expires.
const (
	providerRefreshLease    = 60 * time.Second
	providerRefreshDeadline = 45 * time.Second
)

type providerSessionRow struct {
	id, userID string
	ciphertext []byte
	expiresAt  sql.NullTime
	version    int64
}

// refreshProviderSession rotates the provider's refresh token without holding a database
// transaction or row lock across the provider call. Requests for one session share a
// single call in this process (as teleport lib/web/sessions.go sessionGroup does); across
// processes a short lease on the session row lets only one holder send the single-use
// token, and the others wait for its stored result.
func (s *Service) refreshProviderSession(ctx context.Context, sessionHash, subject, sessionID string) error {
	refresher, ok := s.verifier.(interface {
		RefreshSession(context.Context, string) (SignInProfile, error)
	})
	if !ok {
		return ErrSignInUnavailable
	}
	row, fresh, err := s.readProviderSession(ctx, sessionHash, subject, sessionID)
	if err != nil || fresh {
		return err
	}
	// One caller's cancellation must not fail the others waiting on the shared call;
	// the provider timeout below still bounds it.
	result := s.providerRefresh.DoChan(row.id, func() (any, error) {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerRefreshDeadline)
		defer cancel()
		return nil, s.rotateProviderSession(shared, refresher.RefreshSession, sessionHash, subject, sessionID)
	})
	select {
	case r := <-result:
		return r.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) readProviderSession(ctx context.Context, sessionHash, subject, sessionID string) (providerSessionRow, bool, error) {
	var row providerSessionRow
	err := s.db.SQL().QueryRowContext(ctx, providerSessionSelect, sessionHash, sessionID, subject).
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

func (s *Service) rotateProviderSession(ctx context.Context, refresh func(context.Context, string) (SignInProfile, error), sessionHash, subject, sessionID string) error {
	row, holder, err := s.leaseProviderRefresh(ctx, sessionHash, subject, sessionID)
	if err != nil || holder == "" {
		return err
	}
	defer func() { // no-op once the write or a revoke cleared the lease
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = s.db.SQL().ExecContext(releaseCtx, `UPDATE paperboat.sessions SET refresh_lease_until=NULL, refresh_lease_holder=NULL
			WHERE id=$1 AND refresh_lease_holder=$2`, row.id, holder)
	}()
	refreshToken, err := secrets.Decrypt(s.providerEncryptionKey, row.ciphertext)
	if err != nil {
		return fmt.Errorf("decrypt provider refresh credential: %w", err)
	}
	providerCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var profile SignInProfile
	attempt := 0
	for ; attempt < 2; attempt++ {
		profile, err = refresh(providerCtx, refreshToken)
		if err == nil || errors.Is(err, ErrProviderSessionEnded) || attempt == 1 {
			break
		}
		select {
		case <-providerCtx.Done():
			return errors.Join(ErrSignInUnavailable, providerCtx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	// A refusal after a failed first try may mean that try used the token: not proof of an ended session.
	if err != nil && (!errors.Is(err, ErrProviderSessionEnded) || attempt > 0) {
		return errors.Join(ErrSignInUnavailable, err, providerCtx.Err())
	}
	if err != nil {
		return s.revokeProviderSession(ctx, row, holder, sessionHash, subject, sessionID)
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
		workos_access_expires_at=$2, refresh_lease_until=NULL, refresh_lease_holder=NULL, updated_at=now(), version=version+1
		WHERE id=$3 AND version=$4 AND refresh_lease_holder=$5 AND revoked_at IS NULL`, replacement, profile.AccessExpiresAt, row.id, row.version, holder)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		_ = tx.Rollback() // the read below takes its own connection
		return s.afterLostRefreshRace(ctx, sessionHash, subject, sessionID)
	}
	var byCompany bool
	if err = tx.QueryRowContext(ctx, `SELECT by_company FROM paperboat.sessions WHERE id=$1`, row.id).Scan(&byCompany); err != nil {
		return err
	}
	if byCompany {
		return tx.Commit()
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
	if _, err = tx.ExecContext(ctx, `UPDATE paperboat.users SET canonical_email=CASE WHEN canonical_email IS NULL THEN NULL ELSE paperboat.canonical_email_address($1) END, primary_email=$1, email_verified=$2 AND made_by_company IS NULL,
		updated_at=now(), version=version+1 WHERE id=$3`, strings.ToLower(strings.TrimSpace(profile.Email)), profile.EmailVerified, row.userID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE paperboat.user_identities SET email=$1, updated_at=now()
		WHERE user_id=$2 AND provider='workos' AND provider_subject=$3`, strings.ToLower(strings.TrimSpace(profile.Email)), row.userID, subject); err != nil {
		return err
	}
	return tx.Commit()
}

// leaseProviderRefresh makes this process the only one that sends the session's refresh token,
// or waits for the holder's stored result. holder is "" when the stored session is fresh.
func (s *Service) leaseProviderRefresh(ctx context.Context, sessionHash, subject, sessionID string) (providerSessionRow, string, error) {
	holder := rand.Text()
	for {
		row, fresh, err := s.readProviderSession(ctx, sessionHash, subject, sessionID)
		if err != nil || fresh {
			return row, "", err
		}
		result, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.sessions
			SET refresh_lease_until=now()+make_interval(secs => $3), refresh_lease_holder=$2
			WHERE id=$1 AND version=$4 AND revoked_at IS NULL AND (refresh_lease_until IS NULL OR refresh_lease_until<now())`,
			row.id, holder, providerRefreshLease.Seconds(), row.version)
		if err != nil {
			return row, "", err
		}
		if n, err := result.RowsAffected(); err != nil {
			return row, "", err
		} else if n == 1 {
			return row, holder, nil
		}
		select {
		case <-ctx.Done():
			return row, "", errors.Join(ErrSignInUnavailable, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// revokeProviderSession ends a session the provider refused. Only the lease holder of the unchanged
// version revokes, so a refusal can never end a session another process rotated.
func (s *Service) revokeProviderSession(ctx context.Context, row providerSessionRow, holder, sessionHash, subject, sessionID string) error {
	result, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.sessions SET revoked_at=now(), workos_refresh_token_ciphertext=NULL,
		refresh_lease_until=NULL, refresh_lease_holder=NULL, updated_at=now(), version=version+1
		WHERE id=$1 AND version=$2 AND refresh_lease_holder=$3`, row.id, row.version, holder)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return s.afterLostRefreshRace(ctx, sessionHash, subject, sessionID)
	}
	return ErrUnauthenticated
}

// afterLostRefreshRace accepts the session another writer stored if it is still valid and fresh.
func (s *Service) afterLostRefreshRace(ctx context.Context, sessionHash, subject, sessionID string) error {
	_, fresh, err := s.readProviderSession(ctx, sessionHash, subject, sessionID)
	if err != nil {
		return err
	}
	if !fresh {
		return ErrSignInUnavailable
	}
	return nil
}
