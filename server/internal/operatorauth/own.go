package operatorauth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// What a signed-in operator changes about themselves. A stolen session must not be enough to change how they sign in, so
// that needs a fresh authenticator code (never a recovery code).

// confirmed runs apply for a complete session that proves itself with a fresh authenticator code. A wrong code, or
// proven=false (a wrong password beside it), counts towards the sign-in lockout, is recorded as `failed` and answers
// ErrMFAInvalid without saying which of the two was wrong. While the operator is locked out it answers ErrLocked.
func (s *Service) confirmed(ctx context.Context, token, csrf, code string, proven bool, failed string, apply func(ctx context.Context, tx *db.Tx, p pendingSession) error) error {
	code = normalizeCode(code)
	var invalid bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		invalid = false
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if p.pending || !p.enrolled {
			return ErrMFAState
		}
		secret, lastUsed, err := s.lockedSecret(ctx, tx, p.operatorID, true)
		if err != nil {
			return err
		}
		step := matchTOTP(secret, code, s.clock(), lastUsed)
		if step == 0 || !proven {
			invalid = true
			return fail(ctx, tx, p.operatorID, s.audit(), failed)
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.operator_totp SET last_used_step=$2 WHERE operator_id=$1`, p.operatorID, step); err != nil {
			return err
		}
		return apply(ctx, tx, p)
	})
	if err == nil && invalid {
		return ErrMFAInvalid
	}
	return err
}

func (s *Service) ownEvent(ctx context.Context, tx *db.Tx, p pendingSession, event string, changes ...audit.Change) error {
	return s.audit().WriteTx(ctx, tx, audit.Event{ActorUserID: p.operatorID, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "operator_mfa", ResourceID: p.operatorID, Changes: changes})
}

func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 80 && !strings.ContainsFunc(name, unicode.IsControl)
}

// Rename changes what colleagues see the operator called. It opens nothing, so the session alone is enough.
func (s *Service) Rename(ctx context.Context, token, csrf, name string) error {
	if name = strings.TrimSpace(name); !validName(name) {
		return ErrName
	}
	return s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if p.pending {
			return ErrMFAState
		}
		var before string
		if err = tx.QueryRow(ctx, `SELECT display_name FROM paperboat.operator_accounts WHERE id=$1 FOR UPDATE`, p.operatorID).Scan(&before); err != nil || before == name {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.operator_accounts SET display_name=$2 WHERE id=$1`, p.operatorID, name); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.renamed", audit.Change{Field: "name", Before: before, After: name})
	})
}

// endOthers signs the operator out everywhere but here.
func endOthers(ctx context.Context, tx *db.Tx, operatorID, token string) error {
	_, err := tx.Exec(ctx, `UPDATE paperboat.operator_sessions SET revoked_at=now() WHERE operator_id=$1 AND token_hash<>$2 AND revoked_at IS NULL`, operatorID, hash(token))
	return err
}

// RegenerateRecoveryCodes replaces the operator's recovery codes; the old ones stop working.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, token, csrf, code string) (codes []string, err error) {
	err = s.confirmed(ctx, token, csrf, code, true, "operator.recovery_codes_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) (err error) {
		if codes, err = newRecoveryCodes(ctx, tx, p.operatorID); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.recovery_codes_replaced")
	})
	return codes, err
}

// ChangePassword needs the present password beside the code and ends the operator's other sessions. ErrPassword says the
// new one is too short or too long.
func (s *Service) ChangePassword(ctx context.Context, token, csrf, present, next, code string) error {
	account, err := s.Authenticate(ctx, token, csrf, true)
	if err != nil {
		return err
	}
	var stored string
	if err = s.Store.SQL().QueryRowContext(ctx, `SELECT password_hash FROM paperboat.operator_accounts WHERE id=$1`, account.ID).Scan(&stored); err != nil {
		return err
	}
	// Both hashes are computed with no transaction open, like Login's.
	proven := verifyPassword(stored, present)
	encoded, err := passwordHash(next)
	if errors.Is(err, ErrInvalid) {
		return ErrPassword
	}
	if err != nil {
		return err
	}
	return s.confirmed(ctx, token, csrf, code, proven, "operator.password_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) error {
		tag, err := tx.Exec(ctx, `UPDATE paperboat.operator_accounts SET password_hash=$2,failed_attempts=0 WHERE id=$1 AND password_hash=$3`, p.operatorID, encoded, stored)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrInvalid // changed in another window meanwhile
		}
		// A next authenticator somebody else began with the old password goes with it.
		if _, err = tx.Exec(ctx, `UPDATE paperboat.operator_totp SET next_secret_cipher=NULL,next_expires_at=NULL WHERE operator_id=$1`, p.operatorID); err != nil {
			return err
		}
		if err = endOthers(ctx, tx, p.operatorID, token); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.password_changed")
	})
}

// ReplaceStart makes the operator's next authenticator, valid for a quarter of an hour. The present one keeps working
// until ReplaceConfirm proves the next, so giving up halfway changes nothing.
func (s *Service) ReplaceStart(ctx context.Context, token, csrf, code string) (out Enrollment, err error) {
	encoded, cipher, err := s.newSecret()
	if err != nil {
		return Enrollment{}, err
	}
	err = s.confirmed(ctx, token, csrf, code, true, "operator.authenticator_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) error {
		out = enrollment(p.email, encoded)
		_, err := tx.Exec(ctx, `UPDATE paperboat.operator_totp SET next_secret_cipher=$2,next_expires_at=$3 WHERE operator_id=$1`, p.operatorID, cipher, time.Now().Add(pendingLifetime))
		return err
	})
	if err != nil {
		return Enrollment{}, err
	}
	return out, nil
}

// ReplaceConfirm swaps in the next authenticator once a code of it proves it works: new recovery codes, and the
// operator's other sessions end.
func (s *Service) ReplaceConfirm(ctx context.Context, token, csrf, code string) (codes []string, err error) {
	key, err := s.key()
	if err != nil {
		return nil, err
	}
	code = normalizeCode(code)
	var invalid bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		invalid = false
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if p.pending {
			return ErrMFAState
		}
		var cipher []byte
		err = tx.QueryRow(ctx, `SELECT next_secret_cipher FROM paperboat.operator_totp WHERE operator_id=$1 AND next_secret_cipher IS NOT NULL AND next_expires_at>now() FOR UPDATE`, p.operatorID).Scan(&cipher)
		if operatorAuthNoRowsOnly(err) {
			return ErrMFAState
		}
		if err != nil {
			return err
		}
		if err = refuseLocked(ctx, tx, p.operatorID); err != nil {
			return err
		}
		secret, err := openSecret(key, cipher)
		if err != nil {
			return err
		}
		step := matchTOTP(secret, code, s.clock(), 0)
		if step == 0 {
			invalid = true
			return fail(ctx, tx, p.operatorID, s.audit(), "operator.authenticator_failed")
		}
		if _, err = tx.Exec(ctx, `UPDATE paperboat.operator_totp SET secret_cipher=next_secret_cipher,confirmed_at=now(),last_used_step=$2,next_secret_cipher=NULL,next_expires_at=NULL WHERE operator_id=$1`, p.operatorID, step); err != nil {
			return err
		}
		if codes, err = newRecoveryCodes(ctx, tx, p.operatorID); err != nil {
			return err
		}
		if err = endOthers(ctx, tx, p.operatorID, token); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.authenticator_replaced")
	})
	if err == nil && invalid {
		err = ErrMFAInvalid
	}
	if err != nil {
		return nil, err
	}
	return codes, nil
}
