package operatorauth

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// What a signed-in operator changes about themselves. A stolen session must not be enough to change how they sign in, so
// that needs a fresh authenticator code (never a recovery code).

// confirmed runs apply for a complete session that proves itself with a fresh authenticator code. A wrong code, or
// proven=false (a wrong password beside it), counts towards the sign-in lockout, is recorded as `failed` and answers
// ErrMFAInvalid without saying which of the two was wrong. While the operator is locked out it answers ErrLocked.
func (s *Service) confirmed(ctx context.Context, token, csrf, code string, proven bool, failed string, apply func(ctx context.Context, tx *db.Tx, p pendingSession) error) error {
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
		// A wrong password leaves the code unspent, so the next try need not wait for a new one.
		ok := proven
		if proven {
			ok, err = p.kind.SpendTOTP(ctx, tx, s.SecretKey, p.holder, code, s.clock(), true)
		} else {
			err = p.kind.RefuseLocked(ctx, tx, p.holder)
		}
		if err != nil {
			return err
		}
		if !ok {
			invalid = true
			return s.fail(ctx, tx, p, failed)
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
	_, err := tx.Exec(ctx, `UPDATE paperboat.operator_sessions SET revoked_at=now() WHERE operator_id=$1 AND token_hash<>$2 AND revoked_at IS NULL`, operatorID, credentials.Hash(token))
	return err
}

// RegenerateRecoveryCodes replaces the operator's recovery codes; the old ones stop working.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, token, csrf, code string) (codes []string, err error) {
	err = s.confirmed(ctx, token, csrf, code, true, "operator.recovery_codes_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) (err error) {
		if codes, err = p.kind.NewRecoveryCodes(ctx, tx, p.holder); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.recovery_codes_replaced")
	})
	return codes, err
}

// ChangePassword needs the present password beside the code and ends the operator's other sessions. ErrPassword and
// ErrPasswordCommon say what is wrong with the new one. On a server with its own accounts it is the account's password.
func (s *Service) ChangePassword(ctx context.Context, token, csrf, present, next, code string) error {
	// Both hashes are computed with no transaction open, like Login's.
	stored, proven, err := s.provePassword(ctx, token, csrf, present)
	if err != nil {
		return err
	}
	encoded, err := credentials.HashPassword(ctx, next)
	if err != nil {
		return err
	}
	return s.confirmed(ctx, token, csrf, code, proven, "operator.password_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) error {
		changed, err := p.kind.ChangePassword(ctx, tx, p.holder, stored, encoded)
		if err != nil {
			return err
		}
		if !changed {
			return ErrInvalid // changed in another window meanwhile
		}
		if err = p.kind.Clear(ctx, tx, p.holder); err != nil {
			return err
		}
		// A next authenticator somebody else began with the old password goes with it.
		if err = p.kind.DropNext(ctx, tx, p.holder); err != nil {
			return err
		}
		if err = s.endOtherSignIns(ctx, tx, p, token); err != nil {
			return err
		}
		return s.ownEvent(ctx, tx, p, "operator.password_changed")
	})
}

// provePassword compares present with the password of the signed-in operator, and answers the hash it compared with.
func (s *Service) provePassword(ctx context.Context, token, csrf, present string) (stored string, proven bool, err error) {
	account, err := s.Authenticate(ctx, token, csrf, true)
	if err != nil {
		return "", false, err
	}
	if stored, err = s.passwordOf(ctx, account.ID); err != nil {
		return "", false, err
	}
	proven, _, err = credentials.VerifyPassword(ctx, stored, present)
	return stored, proven, err
}

// passwordOf is the hash an operator signs in with, unsetPassword for an operator who only signs in through a provider.
func (s *Service) passwordOf(ctx context.Context, operatorID string) (stored string, err error) {
	err = s.Store.SQL().QueryRowContext(ctx, `SELECT `+storedPassword+` FROM paperboat.operator_accounts a LEFT JOIN paperboat.user_credentials c ON c.user_id=a.user_id WHERE a.id=$1`, operatorID).Scan(&stored)
	return stored, err
}

// endOtherSignIns ends the operator's other sessions, and on a server with its own accounts those of the account too.
func (s *Service) endOtherSignIns(ctx context.Context, tx *db.Tx, p pendingSession, token string) error {
	if s.Changed != nil && p.holder != p.operatorID {
		if err := s.Changed(ctx, tx, p.holder); err != nil {
			return err
		}
	}
	return endOthers(ctx, tx, p.operatorID, token)
}

// ReplaceStart makes the operator's next authenticator, valid for a quarter of an hour. The present one keeps working
// until ReplaceConfirm proves the next, so giving up halfway changes nothing.
func (s *Service) ReplaceStart(ctx context.Context, token, csrf, code string) (out Enrollment, err error) {
	encoded, cipher, err := credentials.NewSecret(s.SecretKey)
	if err != nil {
		return Enrollment{}, err
	}
	err = s.confirmed(ctx, token, csrf, code, true, "operator.authenticator_failed", func(ctx context.Context, tx *db.Tx, p pendingSession) error {
		out = enrollment(p.email, encoded)
		return p.kind.StartNext(ctx, tx, p.holder, cipher, time.Now().Add(pendingLifetime))
	})
	if err != nil {
		return Enrollment{}, err
	}
	return out, nil
}

// ReplaceConfirm swaps in the next authenticator once a code of it proves it works: new recovery codes, and the
// operator's other sessions end.
func (s *Service) ReplaceConfirm(ctx context.Context, token, csrf, code string) (codes []string, err error) {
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
		ok, err := p.kind.ConfirmNext(ctx, tx, s.SecretKey, p.holder, code, s.clock())
		if err != nil {
			return err
		}
		if !ok {
			invalid = true
			return s.fail(ctx, tx, p, "operator.authenticator_failed")
		}
		if codes, err = p.kind.NewRecoveryCodes(ctx, tx, p.holder); err != nil {
			return err
		}
		if err = s.endOtherSignIns(ctx, tx, p, token); err != nil {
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
