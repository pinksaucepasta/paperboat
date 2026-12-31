package operatorauth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The second factor itself (codes, recovery codes, the lock) is package credentials; this file is an operator's way through it.
const (
	pendingLifetime = 15 * time.Minute
)

var (
	// ErrMFAInvalid: the code is wrong, expired, already used or not a recovery code. One answer for all of them.
	ErrMFAInvalid = errors.New("invalid operator second factor")
	// ErrMFAState: the step does not fit the operator's state (enrolling when enrolled, verifying before enrolling).
	ErrMFAState = credentials.ErrNoFactor
	// ErrMFAUnavailable: no encryption key is configured, so a TOTP secret cannot be stored safely.
	ErrMFAUnavailable = credentials.ErrNoKey
)

// MFAState is what an operator's session still needs: "enroll" (no authenticator yet), "verify" (a code), or
// "verified" (complete).
type MFAState string

const (
	MFAEnroll   MFAState = "enroll"
	MFAVerify   MFAState = "verify"
	MFAVerified MFAState = "verified"
)

// Enrollment is the authenticator setup shown once: the key to type in and the otpauth URI a QR code carries.
type Enrollment struct {
	Secret string `json:"secret"`
	URI    string `json:"otpauth_uri"`
}

// pendingSession is a session with what it still needs. kind and holder say whose password and second factor count: the
// operator's own, or those of the account the operator is.
type pendingSession struct {
	operatorID, email string
	kind              credentials.Kind
	holder            string
	pending           bool
	enrolled          bool
}

func holderOf(operatorID string, userID *string) (credentials.Kind, string) {
	if userID != nil {
		return credentials.People, *userID
	}
	return credentials.Operators, operatorID
}

func (s *Service) loadSession(ctx context.Context, tx *db.Tx, token, csrf string) (pendingSession, error) {
	var p pendingSession
	var csrfHash []byte
	var userID *string
	var anyAddress bool
	err := tx.QueryRow(ctx, `SELECT a.id,a.email,a.user_id,s.any_address,s.mfa_pending,s.csrf_hash
 FROM paperboat.operator_sessions s JOIN paperboat.operator_accounts a ON a.id=s.operator_id
 WHERE s.token_hash=$1 AND s.revoked_at IS NULL AND s.expires_at>now() AND `+activeOperator, credentials.Hash(token)).Scan(&p.operatorID, &p.email, &userID, &anyAddress, &p.pending, &csrfHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return p, ErrInvalid
		}
		return p, err
	}
	if csrf == "" || subtle.ConstantTimeCompare(credentials.Hash(csrf), csrfHash) != 1 {
		return p, ErrInvalid
	}
	if err = checkAddress(ctx, tx, userID, anyAddress); err != nil {
		return p, err
	}
	p.kind, p.holder = holderOf(p.operatorID, userID)
	p.enrolled, err = p.kind.Enrolled(ctx, tx, p.holder)
	return p, err
}

func enrollment(email, encoded string) Enrollment {
	return Enrollment{Secret: encoded, URI: credentials.TOTPURI(email, encoded)}
}

// EnrollStart creates (or replaces) the operator's unconfirmed authenticator secret. Only a pending session of an
// operator with no confirmed authenticator may do this; ReplaceStart swaps a confirmed one.
func (s *Service) EnrollStart(ctx context.Context, token, csrf string) (Enrollment, error) {
	encoded, cipher, err := credentials.NewSecret(s.SecretKey)
	if err != nil {
		return Enrollment{}, err
	}
	var out Enrollment
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if !p.pending || p.enrolled {
			return ErrMFAState
		}
		if err = p.kind.StartTOTP(ctx, tx, p.holder, cipher); err != nil {
			return err
		}
		out = enrollment(p.email, encoded)
		return nil
	})
	return out, err
}

// fail counts a wrong code or password towards the lock and records it. Prior art for one lock over both: teleport
// lib/auth/password.go.
func (s *Service) fail(ctx context.Context, tx *db.Tx, p pendingSession, event string) error {
	locked, err := p.kind.Fail(ctx, tx, p.holder)
	if err != nil {
		return err
	}
	return s.audit().WriteTx(ctx, tx, audit.Event{ActorUserID: p.operatorID, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "operator_mfa", ResourceID: p.operatorID, Metadata: map[string]any{"locked": locked}})
}

// complete ends the pending state: the session becomes a full eight-hour session, under a new token, so that nobody who knew
// the pending one has it. Prior art: authelia internal/handlers/handler_sign_totp.go.
func complete(ctx context.Context, tx *db.Tx, token string) (Session, error) {
	full := Session{Token: credentials.Token(), CSRF: credentials.Token(), ExpiresAt: time.Now().UTC().Add(sessionLifetime), MFA: MFAVerified}
	_, err := tx.Exec(ctx, `UPDATE paperboat.operator_sessions SET token_hash=$2,csrf_hash=$3,mfa_pending=false,expires_at=$4 WHERE token_hash=$1`,
		credentials.Hash(token), credentials.Hash(full.Token), credentials.Hash(full.CSRF), full.ExpiresAt)
	return full, err
}

// EnrollConfirm proves the operator's authenticator works: the code must match the unconfirmed secret. It confirms
// the factor, returns the recovery codes (shown once) and completes the session. A wrong code is returned as
// ErrMFAInvalid after being counted (the transaction commits the count, so the error is returned separately).
func (s *Service) EnrollConfirm(ctx context.Context, token, csrf, code string) (codes []string, full Session, err error) {
	var invalid bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		invalid = false
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if !p.pending || p.enrolled {
			return ErrMFAState
		}
		ok, err := p.kind.SpendTOTP(ctx, tx, s.SecretKey, p.holder, code, s.clock(), false)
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
		if err = p.kind.Clear(ctx, tx, p.holder); err != nil {
			return err
		}
		if full, err = complete(ctx, tx, token); err != nil {
			return err
		}
		return s.audit().WriteTx(ctx, tx, audit.Event{ActorUserID: p.operatorID, ActorType: audit.ActorAdmin, EventType: "operator.authenticator_added", ResourceType: "operator_mfa", ResourceID: p.operatorID})
	})
	if err == nil && invalid {
		err = ErrMFAInvalid
	}
	if err != nil {
		return nil, Session{}, err
	}
	return codes, full, nil
}

// Verify completes a pending session with a TOTP code or an unused recovery code, and answers the full one.
func (s *Service) Verify(ctx context.Context, token, csrf, code string) (out Session, err error) {
	// Nothing about passkeys where the panel takes none.
	takes := s.mayLogin(ctx)
	if takes != nil && !errors.Is(takes, ErrPasswordOff) && !errors.Is(takes, ErrAddress) {
		return Session{}, takes
	}
	var invalid bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		invalid = false
		p, err := s.loadSession(ctx, tx, token, csrf)
		if err != nil {
			return err
		}
		if !p.pending || !p.enrolled {
			return ErrMFAState
		}
		event, metadata := "operator.signed_in", map[string]any{}
		ok, app := false, credentials.IsTOTPCode(credentials.NormalizeCode(code))
		if app {
			ok, err = p.kind.SpendTOTP(ctx, tx, s.SecretKey, p.holder, code, s.clock(), true)
		} else {
			var left int
			if ok, left, err = p.kind.SpendRecovery(ctx, tx, p.holder, code); ok {
				event, metadata = "operator.recovery_code_used", map[string]any{"codes_left": left}
			}
		}
		if err != nil {
			return err
		}
		if !ok {
			invalid = true
			return s.fail(ctx, tx, p, "operator.sign_in_failed")
		}
		if out, err = s.signedInTx(ctx, tx, p, token, event, metadata); err != nil {
			return err
		}
		if takes == nil {
			// Not after a recovery code: something is lost, no moment to offer more.
			out.Passkeys, err = s.Passkeys.AfterSignInTx(ctx, tx, p.operatorID, p.email, app)
		}
		return err
	})
	if err == nil && invalid {
		err = ErrMFAInvalid
	}
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// signedInTx completes a pending session once both factors are proven, and records it.
func (s *Service) signedInTx(ctx context.Context, tx *db.Tx, p pendingSession, token, event string, metadata map[string]any) (Session, error) {
	if err := p.kind.Clear(ctx, tx, p.holder); err != nil {
		return Session{}, err
	}
	full, err := complete(ctx, tx, token)
	if err != nil {
		return Session{}, err
	}
	return full, s.audit().WriteTx(ctx, tx, audit.Event{ActorUserID: p.operatorID, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "operator_mfa", ResourceID: p.operatorID, Metadata: metadata})
}

func (s *Service) audit() *audit.Writer { return audit.NewWriter(s.Store) }

// CheckTOTP spends one authenticator code of the operator, at this moment: the same ±1 step tolerance and replay
// refusal as sign-in, and a wrong code counts against the same lockout. Recovery codes are not accepted: a guarded
// action needs the authenticator itself. It returns ErrMFAInvalid for a wrong, expired or already used code
// and ErrLocked while the operator is locked out.
func (s *Service) CheckTOTP(ctx context.Context, operatorID, code string) error {
	if !credentials.IsTOTPCode(credentials.NormalizeCode(code)) {
		return ErrMFAInvalid
	}
	var invalid bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		invalid = false
		var userID *string
		if err := tx.QueryRow(ctx, `SELECT user_id FROM operator_accounts WHERE id=$1`, operatorID).Scan(&userID); err != nil {
			return err
		}
		p := pendingSession{operatorID: operatorID}
		p.kind, p.holder = holderOf(operatorID, userID)
		ok, err := p.kind.SpendTOTP(ctx, tx, s.SecretKey, p.holder, code, s.clock(), true)
		if err != nil || ok {
			return err
		}
		invalid = true
		return s.fail(ctx, tx, p, "operator.sign_in_failed")
	})
	if err == nil && invalid {
		return ErrMFAInvalid
	}
	return err
}
