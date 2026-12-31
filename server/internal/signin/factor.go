package signin

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// spendCodeTx uses up a code of the authenticator or a recovery code. False: wrong, and counted.
func (s *Service) spendCodeTx(ctx context.Context, tx *db.Tx, userID, code string) (bool, error) {
	var ok bool
	var err error
	if credentials.IsTOTPCode(credentials.NormalizeCode(code)) {
		ok, err = credentials.People.SpendTOTP(ctx, tx, s.Key, userID, code, time.Now(), true)
	} else {
		var left int
		if ok, left, err = credentials.People.SpendRecovery(ctx, tx, userID, code); ok && err == nil {
			err = s.eventTx(ctx, tx, userID, "user.recovery_code_used", map[string]any{"left": left})
		}
	}
	if errors.Is(err, credentials.ErrNoFactor) {
		return false, ErrFactorOff
	}
	if err != nil || ok {
		return ok, err
	}
	return false, s.failTx(ctx, tx, userID)
}

// VerifyFactor completes the sign-in in cookie with a code.
func (s *Service) VerifyFactor(ctx context.Context, cookie, csrf, code string) (Outcome, error) {
	var out Outcome
	var right bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, right = Outcome{}, false
		w, err := takeWaitingTx(ctx, tx, cookie, stepFactor)
		if err != nil {
			return err
		}
		if err = w.checkCSRF(csrf); err != nil {
			return err
		}
		if err = s.Auth.MaySignInTx(ctx, tx, w.userID); err != nil {
			return err
		}
		if right, err = s.spendCodeTx(ctx, tx, w.userID, code); err != nil || !right {
			return err
		}
		if err = dropWaitingTx(ctx, tx, cookie); err != nil {
			return err
		}
		// Somebody who needs a recovery code has lost something: no moment to offer more.
		out, err = s.finishTx(ctx, tx, w.userID, w.method, w.method == methodPassword && credentials.IsTOTPCode(credentials.NormalizeCode(code)))
		return err
	})
	if err == nil && !right {
		return Outcome{}, ErrWrongCode
	}
	return out, err
}

// Person is who sets up a second factor: signed in, or on the way and required to.
type Person struct {
	UserID, SessionID string // signed in
	Cookie, CSRF      string // on the way
}

// holderTx is the person's account; w is set for an unfinished sign-in.
func holderTx(ctx context.Context, tx *db.Tx, p Person) (userID string, w *waiting, err error) {
	if p.UserID != "" {
		return p.UserID, nil, nil
	}
	found, err := takeWaitingTx(ctx, tx, p.Cookie, stepFactorSetup)
	if errors.Is(err, ErrExpired) {
		return "", nil, auth.ErrUnauthenticated
	}
	if err == nil {
		err = found.checkCSRF(p.CSRF)
	}
	return found.userID, &found, err
}

// Enrollment is what the setup page shows: the key as text, and the address in the QR code.
type Enrollment struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauth_url"`
}

// SetupFactor makes an authenticator that ConfirmFactor turns on with its first code. Somebody signed in proves who they are:
// whoever finds an open session must not lock its owner out with an authenticator of their own. On the way in the sign-in is the
// proof.
func (s *Service) SetupFactor(ctx context.Context, p Person, proof Proof) (Enrollment, error) {
	secret, cipher, err := credentials.NewSecret(s.Key)
	if err != nil {
		return Enrollment{}, err
	}
	var email string
	start := func(ctx context.Context, tx *db.Tx, userID string) (err error) {
		if email, err = emailTx(ctx, tx, userID); err != nil {
			return err
		}
		return credentials.People.StartTOTP(ctx, tx, userID, cipher)
	}
	if p.UserID != "" {
		err = s.proven(ctx, p.UserID, proof, func(ctx context.Context, tx *db.Tx) error { return start(ctx, tx, p.UserID) })
	} else {
		err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			userID, _, err := holderTx(ctx, tx, p)
			if err != nil {
				return err
			}
			return start(ctx, tx, userID)
		})
	}
	// Only somebody who has an authenticator is asked for a code.
	if errors.Is(err, credentials.ErrNoFactor) || errors.Is(err, ErrWrongCode) {
		return Enrollment{}, ErrFactorOn
	}
	if err != nil {
		return Enrollment{}, err
	}
	return Enrollment{Secret: secret, OTPAuthURL: credentials.TOTPURI(email, secret)}, nil
}

// ConfirmFactor turns the second factor on and returns the recovery codes, once. A sign-in that waited for it is complete
// then; a signed-in person's other sign-ins end.
func (s *Service) ConfirmFactor(ctx context.Context, p Person, code string) (codes []string, out Outcome, err error) {
	var right bool
	err = s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		codes, out, right = nil, Outcome{}, false
		userID, w, err := holderTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if right, err = credentials.People.SpendTOTP(ctx, tx, s.Key, userID, code, time.Now(), false); err != nil {
			return err
		}
		if !right {
			return s.failTx(ctx, tx, userID)
		}
		if codes, err = credentials.People.NewRecoveryCodes(ctx, tx, userID); err != nil {
			return err
		}
		if err = s.endSignInsTx(ctx, tx, userID, p.SessionID); err != nil {
			return err
		}
		if err = s.eventTx(ctx, tx, userID, "user.second_factor_on", nil); err != nil {
			return err
		}
		if err = s.NoticeTx(ctx, tx, userID, "Two-step sign-in was turned on"); err != nil {
			return err
		}
		if w != nil {
			if err = s.Auth.MaySignInTx(ctx, tx, userID); err != nil {
				return err
			}
			out, err = s.finishTx(ctx, tx, userID, w.method, false)
		}
		return err
	})
	switch {
	case errors.Is(err, credentials.ErrNoFactor):
		err = ErrFactorOff
	case err == nil && !right:
		err = ErrWrongCode
	}
	if err != nil {
		return nil, Outcome{}, err
	}
	return codes, out, nil
}

// withCode runs apply for a signed-in person who proves the second factor again.
func (s *Service) withCode(ctx context.Context, userID, code string, apply func(ctx context.Context, tx *db.Tx) error) error {
	var right bool
	err := s.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		if right, err = s.spendCodeTx(ctx, tx, userID, code); err != nil || !right {
			return err
		}
		return apply(ctx, tx)
	})
	if err == nil && !right {
		return ErrWrongCode
	}
	return err
}

// NewRecoveryCodes replaces the person's recovery codes.
func (s *Service) NewRecoveryCodes(ctx context.Context, userID, code string) (codes []string, err error) {
	err = s.withCode(ctx, userID, code, func(ctx context.Context, tx *db.Tx) (err error) {
		if codes, err = credentials.People.NewRecoveryCodes(ctx, tx, userID); err != nil {
			return err
		}
		if err := s.eventTx(ctx, tx, userID, "user.recovery_codes_replaced", nil); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "New recovery codes were made")
	})
	return codes, err
}

// TurnOffFactor removes the second factor where the rules leave it to the person.
func (s *Service) TurnOffFactor(ctx context.Context, userID, sessionID, code string) error {
	return s.withCode(ctx, userID, code, func(ctx context.Context, tx *db.Tx) error {
		if required, err := factorRequiredTx(ctx, tx, userID); err != nil {
			return err
		} else if required {
			return ErrFactorRequired
		}
		if err := credentials.People.RemoveFactor(ctx, tx, userID); err != nil {
			return err
		}
		if err := s.endSignInsTx(ctx, tx, userID, sessionID); err != nil {
			return err
		}
		if err := s.eventTx(ctx, tx, userID, "user.second_factor_off", nil); err != nil {
			return err
		}
		return s.NoticeTx(ctx, tx, userID, "Two-step sign-in was turned off")
	})
}
